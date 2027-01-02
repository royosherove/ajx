package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/runner"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// ---------------------------------------------------------------- journal

func TestCursorCountsCompleteLinesOnly(t *testing.T) {
	d := newDemo(t, "0")
	record(d.trial, "user", "message", M{"text": "one"})
	record(d.trial, "agent", "note", M{"text": "two"})
	f, _ := os.OpenFile(filepath.Join(StateDir(d.trial), "actions.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"kind": "half-writ`)
	f.Close()
	entries, cursor := readEntries(d.trial, 0)
	if cursor != 2 || len(entries) != 2 || entryN(entries[0]) != 1 || entryN(entries[1]) != 2 {
		t.Fatalf("cursor %d entries %v", cursor, entries)
	}
	later, _ := readEntries(d.trial, 1)
	if len(later) != 1 || later[0]["text"] != "two" {
		t.Fatalf("later %v", later)
	}
}

func TestJournalLinesAreWhatPythonWrites(t *testing.T) {
	d := newDemo(t, "0")
	e := record(d.trial, "user", "message", M{"text": "café \"quoted\"\n", "about": nil, "count": 3})
	data, _ := os.ReadFile(journalPath(d.trial))
	want := `{"actor": "user", "at": "` + util.S(e["at"]) + `", "count": 3, "kind": "message", "text": "café \"quoted\"\n"}` + "\n"
	if string(data) != want {
		t.Fatalf("journal line\n got %q\nwant %q", data, want)
	}
	if entryN(e) != 1 {
		t.Fatalf("n = %v", e["n"])
	}
}

func TestWaitWakesOnANewActionAndOtherwiseTimesOut(t *testing.T) {
	d := newDemo(t, "0")
	_, cursor := readEntries(d.trial, 0)
	time.AfterFunc(400*time.Millisecond, func() { _, _ = message(d.trial, "why did it fail?", nil) })
	began := time.Now()
	woke, err := Wait(nil, d.trial, cursor, 20)
	if err != nil {
		t.Fatal(err)
	}
	if woke["woke"] != "journal" || time.Since(began) > 10*time.Second {
		t.Fatalf("woke %v after %v", woke["woke"], time.Since(began))
	}
	msgs := util.Maps(woke["messages_for_agent"])
	if len(msgs) != 1 || msgs[0]["text"] != "why did it fail?" {
		t.Fatalf("messages %v", msgs)
	}
	quiet, err := Wait(nil, d.trial, util.Int(woke["cursor"], 0), 1)
	if err != nil || quiet["woke"] != "timeout" {
		t.Fatalf("quiet %v %v", quiet["woke"], err)
	}
	if presence(d.trial)["state"] != "seen" {
		t.Fatalf("presence %v", presence(d.trial))
	}
}

func TestAReplyClearsTheMessageForTheAgent(t *testing.T) {
	d := newDemo(t, "0")
	_, n := readEntries(d.trial, 0)
	if _, err := message(d.trial, "is it done?", nil); err != nil {
		t.Fatal(err)
	}
	view, _ := Since(d.trial, 0, true)
	if len(util.List(view["messages_for_agent"])) != 1 {
		t.Fatalf("messages %v", view["messages_for_agent"])
	}
	if _, err := Note(d.trial, "Yes: verified, three asks.", n+1, "agent"); err != nil {
		t.Fatal(err)
	}
	view, _ = Since(d.trial, 0, true)
	if len(util.List(view["messages_for_agent"])) != 0 {
		t.Fatalf("messages %v", view["messages_for_agent"])
	}
	found := false
	for _, c := range util.Maps(view["changes"]) {
		if c["text"] == "Yes: verified, three asks." {
			found = true
		}
	}
	if !found {
		t.Fatal("note missing from changes")
	}
	if _, err := Note(d.trial, "hi", 99, "agent"); err == nil || !strings.Contains(err.Error(), "#99 is not a message") {
		t.Fatalf("reply to a non-message: %v", err)
	}
	if _, err := Note(d.trial, "   ", 0, "agent"); err == nil || err.Error() != "a note needs text" {
		t.Fatalf("empty note: %v", err)
	}
}

// ---------------------------------------------------------------- plan

func TestPlanCoversTheTrialFilePromptAndStartingFiles(t *testing.T) {
	d := newDemo(t, "0")
	sp := d.spec()
	first := planSha(d.trial, sp)
	os.WriteFile(filepath.Join(filepath.Dir(d.trial), "fixture", "orders.json"), []byte("[]\n"), 0o644)
	second := planSha(d.trial, sp)
	os.WriteFile(filepath.Join(filepath.Dir(d.trial), "task-prompt.md"), []byte("Convert the orders.\n"), 0o644)
	third := planSha(d.trial, sp)
	if first == second || second == third || first == third {
		t.Fatalf("plan ids %s %s %s", first, second, third)
	}
}

func TestThePlanCoversTheFilesARunCopies(t *testing.T) {
	d, repo := newNestedDemo(t)
	id := planSha(d.trial, d.spec())
	for _, w := range nestedWrites(repo) {
		writeTree(t, repo, map[string]string{w.path: w.text})
		now := planSha(d.trial, d.spec())
		if (now != id) != w.copied {
			t.Errorf("%s: plan id changed %v, copied %v", w.path, now != id, w.copied)
		}
		id = now
	}
	for path, limit := range map[string]bool{"trials/x/ajx-reports/orders-cli/console-demo/runs/demo-r1": false, "src": true} {
		files := map[string]string{}
		for i := 0; i < 2001; i++ {
			files[fmt.Sprintf("%s/many/%d", path, i)] = ""
		}
		writeTree(t, repo, files)
		if info, _ := PlanInfo(d.trial, d.spec()); (info["complete"] != true) != limit {
			t.Errorf("2001 files in %s: complete %v", path, info["complete"])
		}
		os.RemoveAll(filepath.Join(repo, path, "many"))
	}
	// Two folders in the repo hold the same link text; a way to one of them, outside the repo, is swapped.
	writeTree(t, repo, map[string]string{"v1/g": "one", "v2/g": "two", "v1/d/.k": "", "v2/d/.k": ""})
	for link, target := range map[string]string{"repo/v1/d/m": "../g", "repo/v2/d/m": "../g", "way": "repo/v1/d", "repo/through": "../way"} {
		if err := os.Symlink(target, filepath.Join(d.tmp, link)); err != nil {
			t.Fatal(err)
		}
	}
	id = planSha(d.trial, d.spec())
	os.Remove(filepath.Join(d.tmp, "way"))
	os.Symlink("repo/v2/d", filepath.Join(d.tmp, "way"))
	if planSha(d.trial, d.spec()) == id {
		t.Error("a link below a swapped link leads to another file and left the plan id as it was")
	}
	// The way back into the repo is swapped outside it: the copy gets another file.
	id = planSha(d.trial, d.spec())
	os.Remove(filepath.Join(d.tmp, "hop"))
	os.Symlink("repo/one", filepath.Join(d.tmp, "hop"))
	if now := planSha(d.trial, d.spec()); now == id {
		t.Error("a link that leaves the repo and comes back to another file left the plan id as it was")
	} else {
		id = now
	}
	if err := os.Remove(filepath.Join(repo, "src", "new.txt")); err != nil || planSha(d.trial, d.spec()) == id {
		t.Errorf("a removed starting file left the plan id as it was (%v)", err)
	}
}

func TestRunsAndNewAttemptsKeepThePlanWhenTheTrialIsInsideItsFixture(t *testing.T) {
	d, _ := newNestedDemo(t)
	var cmds []*exec.Cmd
	capture := func(cmd *exec.Cmd, entry M) { cmds = append(cmds, cmd) }
	plan := d.plan()
	if _, err := start(d.trial, StartOpts{Actor: "agent", Via: "chat", Quote: "go"}, plan, "", capture); err != nil {
		t.Fatal(err)
	}
	_ = cmds[0].Wait()
	if _, err := os.Stat(filepath.Join(d.out(), "runs", "demo-r1", "state.json")); err != nil {
		t.Fatal(err)
	}
	if now := *d.plan(); now != *plan {
		t.Fatalf("a run changed its own plan: %s, then %s", *plan, now)
	}
	for i, mode := range []string{"same-folder", "fresh-folder"} {
		if err := restartPreflight(d.trial, d.spec(), mode, d.plan()); err != nil {
			t.Fatalf("restart %s: %v", mode, err)
		}
		if _, err := runAgain(d.trial, AgainOpts{Actor: "agent", Via: "chat", Mode: mode}, d.plan(), capture); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		_ = cmds[i+1].Wait()
	}
}

// Approvals made by an earlier version hold: this id was computed by it.
func TestThePlanIDOfOrdinaryStartingFilesIsUnchanged(t *testing.T) {
	d := newDemo(t, "0")
	fixture := filepath.Join(d.tmp, "plain")
	writeTree(t, fixture, map[string]string{"a/b.txt": "ab", "a-c.txt": "a-c", "a.txt": "a", ".hidden": "h",
		"z/__pycache__/x.pyc": "cache", ".ajx-console/actions.jsonl": "{}"})
	if err := os.Symlink("a.txt", filepath.Join(fixture, "link-to-a")); err != nil {
		t.Fatal(err)
	}
	d.set("task", "fixture_dir", fixture, 0)
	got, complete := treeDigest(fixture, spec.FixtureLeavesOut(d.spec()), d.trial)
	if want := "057ea726818052b71d688ec1ebec6a29be8a4d87aa79c5eaa97c44afde037d09"; got != want || !complete {
		t.Fatalf("digest %s, was %s", got, want)
	}
}

func TestAnApprovalGoesStaleWhenTheTaskChanges(t *testing.T) {
	d := newDemo(t, "0")
	snap := d.snap()
	record(d.trial, "user", "approved", M{"plan": util.Get(snap, "plan", "sha"), "via": "console"})
	if got := util.Get(d.snap(), "plan", "approval", "state"); got != "valid" {
		t.Fatalf("approval %v", got)
	}
	if _, err := savePrompt(d.trial, "Convert orders.json to out.csv.\n", util.Get(snap, "trial", "prompt", "sha256"), "user"); err != nil {
		t.Fatal(err)
	}
	if got := util.Get(d.snap(), "plan", "approval", "state"); got != "stale" {
		t.Fatalf("approval %v", got)
	}
}

func TestAPlanIDPrefixIsAcceptedAndAWrongOneExplained(t *testing.T) {
	d := newDemo(t, "0")
	plan := util.S(util.Get(d.snap(), "plan", "sha"))
	if err := PreflightStart(d.trial, plan[:12]); err != nil {
		t.Fatal(err)
	}
	err := PreflightStart(d.trial, "000000000000")
	if !isConflict(err) || !strings.Contains(err.Error(), "plan mismatch: you passed 000000000000, the current plan is "+plan[:12]) {
		t.Fatalf("mismatch: %v", err)
	}
	if err := PreflightStart(d.trial, ""); !isConflict(err) || !strings.Contains(err.Error(), "you passed nothing") {
		t.Fatalf("empty plan: %v", err)
	}
}

func TestThePlanCoversTrialPluginsButNotTheirCaches(t *testing.T) {
	d := newDemo(t, "0")
	first := planSha(d.trial, d.spec())
	cache := filepath.Join(filepath.Dir(d.trial), "plugins", "__pycache__")
	os.MkdirAll(cache, 0o755)
	os.WriteFile(filepath.Join(cache, "x.pyc"), []byte("cache"), 0o644)
	if planSha(d.trial, d.spec()) != first {
		t.Fatal("a plugin cache changed the plan")
	}
	plugin := filepath.Join(filepath.Dir(d.trial), "plugins", "console_demo.py")
	data, _ := os.ReadFile(plugin)
	os.WriteFile(plugin, append(data, []byte("\n# edited\n")...), 0o644)
	if planSha(d.trial, d.spec()) == first {
		t.Fatal("a plugin edit did not change the plan")
	}
}

func TestAStartRequestNothingFollowedDoesNotStayStarting(t *testing.T) {
	d := newDemo(t, "0")
	f, _ := os.OpenFile(filepath.Join(StateDir(d.trial), "actions.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"at": "2026-01-01T10:00:00Z", "actor": "user", "kind": "start_requested"}` + "\n")
	f.Close()
	if got := util.Get(d.snap(), "process", "state"); got != "idle" {
		t.Fatalf("state %v", got)
	}
}

func TestPromptLintFlagsHintsWithoutBlocking(t *testing.T) {
	found := lintPrompt("This is a test for AJX; there is a known bug, so find a workaround.")
	whys := map[string]bool{}
	for _, f := range util.Maps(found) {
		whys[util.S(f["why"])] = true
	}
	want := []string{"names AJX", "tells the worker it is observed", "mentions an expected problem", "suggests a workaround"}
	if len(whys) != len(want) {
		t.Fatalf("lint %v", whys)
	}
	for _, w := range want {
		if !whys[w] {
			t.Fatalf("lint missing %q: %v", w, whys)
		}
	}
	if len(lintPrompt("Convert the three orders to CSV.")) != 0 {
		t.Fatal("clean prompt flagged")
	}
}

// ---------------------------------------------------------------- edits

var sample = strings.Join([]string{
	"[trial]", `id = "x"`, "timeout_seconds = 60   # keep this note", "# max_budget_usd = 5   # example", "",
	"[[cells]]", `id = "a"`, `harness = "fake"`, "", "[[cells]]", `id = "b"`, `harness = "fake"`, `# model = "m"`, "",
	"[reporter]", `harness = "fake"`, ""}, "\n")

func TestSetValueKeepsCommentsAndReplacesCommentedExamples(t *testing.T) {
	must := func(s string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	text := must(SetValue(sample, "trial", "timeout_seconds", 120, 0))
	if !strings.Contains(text, "timeout_seconds = 120  # keep this note") {
		t.Fatal(text)
	}
	text = must(SetValue(text, "trial", "max_budget_usd", 2.5, 0))
	if !strings.Contains(text, "max_budget_usd = 2.5  # example\n") || strings.Contains(text, "# max_budget_usd") {
		t.Fatal(text)
	}
	text = must(SetValue(text, "cells", "model", "big-model", 1))
	if !strings.Contains(text, "id = \"b\"\nharness = \"fake\"\nmodel = \"big-model\"") || strings.Contains(text, `# model = "m"`) {
		t.Fatal(text)
	}
	text = must(SetValue(text, "cells", "model", nil, 1))
	if strings.Contains(text, "big-model") {
		t.Fatal(text)
	}
	text = must(SetValue(text, "reporter", "model", "small", 0))
	if !strings.Contains(text, "[reporter]\nharness = \"fake\"\nmodel = \"small\"") {
		t.Fatal(text)
	}
	text = must(SetValue("[trial]\nid = \"x\"\n", "env", "FOO", "bar", 0))
	if !strings.HasSuffix(text, "\n\n[env]\nFOO = \"bar\"\n") {
		t.Fatalf("%q", text)
	}
}

func TestSetValueRefusesWhatItCannotEditSafely(t *testing.T) {
	if _, err := SetValue("trial = { id = \"x\" }\n", "trial", "repetitions", 2, 0); !isConsoleErr(err) {
		t.Fatalf("inline table: %v", err)
	}
	if _, err := SetValue(sample, "cells", "model", "m", 5); !isConsoleErr(err) || err.Error() != "cells[5] not found" {
		t.Fatalf("missing cell: %v", err)
	}
}

func TestSettingsAreValidatedSavedAndConflictsRefused(t *testing.T) {
	d := newDemo(t, "0")
	base := d.sha()
	if _, err := saveSettings(d.trial, M{"timeout_minutes": 2.0, "repetitions": 3.0}, base, "user"); err != nil {
		t.Fatal(err)
	}
	sp := d.spec()
	if util.Int(util.Get(sp, "trial", "timeout_seconds"), 0) != 120 || util.Int(util.Get(sp, "trial", "repetitions"), 0) != 3 {
		t.Fatalf("saved %v", sp["trial"])
	}
	if !util.Contains(d.kinds(), "settings_changed") {
		t.Fatal("no settings_changed entry")
	}
	if _, err := saveSettings(d.trial, M{"repetitions": 1.0}, base, "user"); !isConflict(err) {
		t.Fatalf("stale base: %v", err)
	}
	before := d.text()
	if _, err := saveSettings(d.trial, M{"repetitions": 0.0}, d.sha(), "user"); !isConsoleErr(err) ||
		err.Error() != "attempts must be between 1 and 50" {
		t.Fatalf("zero attempts: %v", err)
	}
	if d.text() != before {
		t.Fatal("refused settings changed the file")
	}
	if _, err := saveSettings(d.trial, M{"repetitions": 1.5}, d.sha(), "user"); err == nil || err.Error() != "attempts must be a whole number" {
		t.Fatalf("fraction: %v", err)
	}
	if _, err := saveSettings(d.trial, M{}, d.sha(), "user"); err == nil || err.Error() != "nothing to change" {
		t.Fatalf("empty: %v", err)
	}
}

func TestAnEditThatAJXCannotLoadIsNotSaved(t *testing.T) {
	d := newDemo(t, "0")
	before := d.text()
	broken := strings.Replace(before, "harness = \"console-demo\"\n\n[[cells]]", "harness = \"no-such-agent\"\n\n[[cells]]", 1)
	if broken == before {
		t.Fatal("fixture changed")
	}
	if _, err := saveTrialText(d.trial, broken, sha256Hex([]byte(before)), "user"); !isConsoleErr(err) ||
		!strings.HasPrefix(err.Error(), "not saved: ") {
		t.Fatalf("broken edit: %v", err)
	}
	if d.text() != before {
		t.Fatal("broken edit was saved")
	}
	if _, err := saveTrialText(d.trial, strings.Replace(before, "timeout_seconds = 300", "timeout_seconds = 240", 1),
		sha256Hex([]byte(before)), "user"); err != nil {
		t.Fatal(err)
	}
	if util.Int(util.Get(d.spec(), "trial", "timeout_seconds"), 0) != 240 {
		t.Fatal("edit not saved")
	}
	entries, _ := readEntries(d.trial, 0)
	if last(entries, "trial_edited") == nil {
		t.Fatal("no trial_edited entry")
	}
}

func TestTheTaskIsLockedOnceTheOutputFolderHoldsAttempts(t *testing.T) {
	d := newDemo(t, "0")
	out := d.out()
	writeJSONFile(t, filepath.Join(out, "runs", "demo-r1", "state.json"), M{"stages": M{"prepare": M{"status": "done"}}})
	prompt := filepath.Join(filepath.Dir(d.trial), "task-prompt.md")
	sha := func() string { b, _ := os.ReadFile(prompt); return sha256Hex(b) }
	if _, err := savePrompt(d.trial, "Something else.\n", sha(), "user"); err == nil || !strings.Contains(err.Error(), "fresh output folder") {
		t.Fatalf("locked prompt: %v", err)
	}
	result, err := freshOutput(d.trial, d.sha(), "user")
	if err != nil {
		t.Fatal(err)
	}
	if d.out() == out || !strings.HasPrefix(util.S(result["output_dir"]), "ajx-reports/") {
		t.Fatalf("fresh output %v", result)
	}
	if !regexp.MustCompile(`console-demo-\d{8}-\d{6}$`).MatchString(util.S(result["output_dir"])) {
		t.Fatalf("fresh output name %v", result["output_dir"])
	}
	if _, err := savePrompt(d.trial, "Something else.", sha(), "user"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(prompt); string(b) != "Something else.\n" {
		t.Fatalf("prompt %q", b)
	}
}

func TestContractGuardRefusesMixedSettings(t *testing.T) {
	d := newDemo(t, "0")
	out := d.out()
	writeJSONFile(t, filepath.Join(out, "runs", "demo-r1", "state.json"), M{"stages": M{"prepare": M{"status": "done"}}})
	cmd := exec.Command(os.Getenv("AJX_BIN"), "run", d.trial)
	cmd.Dir = filepath.Dir(d.trial)
	_ = os.Remove(filepath.Join(out, "runs", "demo-r1", "state.json"))
	if outB, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fake run: %v %s", err, outB)
	}
	changed := strings.Replace(d.text(), "timeout_seconds = 300", "timeout_seconds = 240", 1)
	if _, err := saveTrialText(d.trial, changed, d.sha(), "user"); err == nil || !strings.Contains(err.Error(), "holds attempts made with the current settings") {
		t.Fatalf("contract guard: %v", err)
	}
}

// ---------------------------------------------------------------- snapshot

func (d *demo) state(stagesMarks map[string]string, extra M) {
	marks := M{}
	for name, status := range stagesMarks {
		marks[name] = M{"status": status, "at": "2026-01-01T10:00:00Z"}
	}
	st := M{"stages": marks}
	for k, v := range extra {
		st[k] = v
	}
	writeJSONFile(d.t, filepath.Join(d.out(), "runs", "demo-r1", "state.json"), st)
	if plan := filepath.Join(d.out(), "matrix-plan.json"); !isFile(plan) { // as `ajx run` records before any attempt
		writeJSONFile(d.t, plan, M{"task_inputs": runner.TaskInputs(d.spec())})
	}
}

func TestARunInReportingShowsItsStageCleanupAndPendingAsks(t *testing.T) {
	d := newDemo(t, "0")
	marks := map[string]string{"extract": "running"}
	for _, s := range []string{"prepare", "execute", "verify", "teardown", "normalize", "narrate", "release"} {
		marks[s] = "done"
	}
	d.state(marks, M{"teardown": M{"status": "failed"}})
	writeJSONFile(t, filepath.Join(d.out(), "runs", "demo-r1", "verify.json"),
		M{"outcome": "partial", "passed": 1, "total": 2, "checks": []any{M{"name": "a", "passed": true}}})
	snap := d.snap()
	run := util.Maps(snap["runs"])[0]
	if run["current"] != "extract" || util.Get(run, "asks", "status") != "generating" || util.Get(run, "verify", "outcome") != "partial" {
		t.Fatalf("run %v %v %v", run["current"], run["asks"], run["verify"])
	}
	rec := util.Maps(run["recovery"])
	if len(rec) != 1 || rec[0]["stages"] != "teardown,render" {
		t.Fatalf("recovery %v", rec)
	}
	out := util.MapOr(snap["output"])
	if util.Int(out["started"], -1) != 1 || util.Int(out["complete"], -1) != 0 || out["resumable"] != true {
		t.Fatalf("output %v", out)
	}
	if !strings.Contains(util.S(util.Get(snap, "locks", "prompt")), "fresh output folder") {
		t.Fatalf("locks %v", snap["locks"])
	}
	// The milestones are journaled once, with Python's texts.
	var progress []string
	entries, _ := readEntries(d.trial, 0)
	for _, e := range entries {
		if e["kind"] == "progress" {
			progress = append(progress, util.S(e["text"]))
		}
	}
	for _, want := range []string{"demo-r1: verification partial (1/2 checks passed)", "demo-r1: task cleanup failed; resources may still exist"} {
		if !util.Contains(progress, want) {
			t.Fatalf("progress %q missing from %v", want, progress)
		}
	}
	n := len(progress)
	d.snap()
	entries, _ = readEntries(d.trial, 0)
	count := 0
	for _, e := range entries {
		if e["kind"] == "progress" {
			count++
		}
	}
	if count != n {
		t.Fatalf("milestones journaled twice: %d then %d", n, count)
	}
	if _, err := os.Stat(filepath.Join(StateDir(d.trial), "seen", "demo-r1.verify.done.2026-01-01T10_00_00Z")); err != nil {
		t.Fatalf("seen marker: %v", err)
	}
}

func TestAChangedTaskCannotResumeAnOutputFolder(t *testing.T) {
	d := newDemo(t, "0")
	d.state(map[string]string{"prepare": "done", "execute": "done", "render": "done"}, nil)
	writeJSONFile(t, filepath.Join(d.out(), "matrix-plan.json"), M{"task_prompt_sha256": strings.Repeat("0", 64), "order": []any{"demo-r1"}})
	if got := util.Get(d.snap(), "output", "blocker_kind"); got != "changed" {
		t.Fatalf("blocker %v", got)
	}
	if _, _, err := preflightStart(d.trial, d.plan()); err == nil || !strings.Contains(err.Error(), "different task prompt") {
		t.Fatalf("preflight: %v", err)
	}
}

// The runner refuses such a folder, so the console must not offer or start an attempt in it.
func TestChangedChecksOrUnrecordedInputsBlockTheOutputFolder(t *testing.T) {
	d := newDemo(t, "0")
	d.state(map[string]string{"prepare": "done", "execute": "done", "render": "done"}, nil)
	plan := filepath.Join(d.out(), "matrix-plan.json")
	text, _ := os.ReadFile(d.trial)
	if err := os.WriteFile(d.trial, []byte(strings.Replace(string(text), `run = "cmp`, `run = "false && cmp`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{"changed", "checks"}, {"unrecorded", "no record of the checks"}} {
		if c[0] == "unrecorded" {
			writeJSONFile(t, plan, M{"order": []any{"demo-r1"}})
		}
		before, _ := os.ReadFile(d.trial)
		output := util.Map(d.snap()["output"])
		if output["blocker_kind"] != "changed" || !strings.Contains(util.S(output["blocker"]), c[1]) ||
			!strings.Contains(util.S(output["blocker"]), "fresh output folder") {
			t.Fatalf("%s: output %v", c[0], output)
		}
		if _, err := RunAgain(d.trial, AgainOpts{Mode: "same-folder", Actor: "user", Via: "console", Plan: planSha(d.trial, d.spec())}); err == nil ||
			!strings.Contains(err.Error(), c[1]) {
			t.Fatalf("%s: run again in the same folder: %v", c[0], err)
		}
		if after, _ := os.ReadFile(d.trial); string(after) != string(before) {
			t.Fatalf("%s: a refused run again changed trial.toml", c[0])
		}
	}
}

// A file that a check can read changed since: the same block, with the file's name.
func TestAChangedFileBlocksTheOutputFolder(t *testing.T) {
	d := newDemo(t, "0")
	d.state(map[string]string{"prepare": "done", "execute": "done", "render": "done"}, nil)
	sp := d.spec()
	writeJSONFile(t, filepath.Join(d.out(), "matrix-plan.json"), M{"task_prompt_sha256": util.Get(sp, "task", "prompt_sha256"), "order": []any{"demo-r1"},
		"task_inputs": runner.TaskInputs(sp)})
	old := time.Now().Add(-time.Hour) // there before this process began
	if err := os.Chtimes(filepath.Join(filepath.Dir(d.trial), "expected.csv"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := spec.CheckInputs(sp).Save(sp); err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(util.S(util.Get(sp, "trial", "output_dir")), spec.InputsFile)
	record := util.ReadMap(recordPath)
	delete(record, "adopted_at") // as a run writes it that made the attempts
	if err := util.WriteJSON(recordPath, record); err != nil {
		t.Fatal(err)
	}

	writeJSONFile(t, filepath.Join(d.out(), "runs", "demo-r1", "verify.json"), M{"window": M{"start": util.Now(), "end": util.Now()}})
	time.Sleep(50 * time.Millisecond) // the file changes after the check, by the clock of the disk too
	if got := util.Get(d.snap(), "output", "blocker_kind"); got != "complete" {
		t.Fatalf("nothing changed: blocker %v", got)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(d.trial), "expected.csv"), []byte("NEVER\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inputsAnswers = map[string]inputsAnswer{} // the page would see it a moment later
	output := util.Map(d.snap()["output"])
	if output["blocker_kind"] != "changed" || !strings.Contains(util.S(output["blocker"]), "expected.csv (changed)") {
		t.Fatalf("output %v", output)
	}
	if _, err := RunAgain(d.trial, AgainOpts{Mode: "same-folder", Actor: "user", Via: "console", Plan: planSha(d.trial, sp)}); err == nil ||
		!strings.Contains(err.Error(), "expected.csv") {
		t.Fatalf("run again in the same folder: %v", err)
	}
}

func TestAFinishedOutputOffersAnotherAttempt(t *testing.T) {
	d := newDemo(t, "0")
	d.state(map[string]string{"prepare": "done", "execute": "done", "render": "done"}, nil)
	sp := d.spec()
	writeJSONFile(t, filepath.Join(d.out(), "matrix-plan.json"), M{"task_prompt_sha256": util.Get(sp, "task", "prompt_sha256"), "order": []any{"demo-r1"},
		"task_inputs": runner.TaskInputs(sp)})
	if got := util.Get(d.snap(), "output", "blocker_kind"); got != "complete" {
		t.Fatalf("blocker %v", got)
	}
	if _, err := addAttempt(d.trial, d.sha(), "user"); err != nil {
		t.Fatal(err)
	}
	out := util.MapOr(d.snap()["output"])
	if out["blocker"] != nil || util.Int(out["planned"], 0) != 2 || out["resumable"] != true {
		t.Fatalf("output %v", out)
	}
}

func TestAWorkerThatNeverStartedIsNamedWithItsError(t *testing.T) {
	d := newDemo(t, "0")
	rd := filepath.Join(d.out(), "runs", "demo-r1")
	marks := M{}
	for _, s := range []string{"prepare", "execute", "verify"} {
		marks[s] = M{"status": "done", "at": "2026-01-01T10:00:05Z"}
	}
	writeJSONFile(t, filepath.Join(rd, "state.json"), M{"stages": marks, "execute": M{
		"exit_code": 1, "stop_reason": "exit_1", "started_at": "2026-01-01T10:00:00Z",
		"stopped_at": "2026-01-01T10:00:03Z", "requested": M{"harness": "console-demo", "model": "sonnet 5.5"}}})
	writeJSONFile(t, filepath.Join(rd, "telemetry.execute.json"), M{"events": []any{M{"kind": "text", "text": "API Error"}},
		"final_text": "API Error (sonnet 5.5): 400 The provided model identifier is invalid."})
	snap := d.snap()
	run := util.Maps(snap["runs"])[0]
	result := util.MapOr(run["result"])
	if result["could_not_start"] != true || !strings.HasPrefix(util.S(result["error"]), "API Error (sonnet 5.5)") || run["model"] != "sonnet 5.5" {
		t.Fatalf("result %v model %v", result, run["model"])
	}
	found := false
	for _, e := range util.Maps(util.Get(snap, "journal", "entries")) {
		if strings.HasPrefix(util.S(e["text"]), "demo-r1: the worker could not start: API Error (sonnet 5.5)") {
			found = true
		}
	}
	if !found {
		t.Fatal("could-not-start milestone missing")
	}
	view, _ := Since(d.trial, 0, true)
	if util.Maps(view["runs"])[0]["could_not_start"] != true {
		t.Fatal("since does not report could_not_start")
	}
}

func TestIconsAndMeaningsComeWithTheSnapshot(t *testing.T) {
	d := newDemo(t, "0")
	vocab := util.MapOr(d.snap()["vocabulary"])
	if util.List(util.Get(vocab, "labels", "Misdirection"))[0] != "\U0001f534" {
		t.Fatalf("labels %v", vocab["labels"])
	}
	meanings := util.MapOr(vocab["meanings"])
	if !strings.Contains(util.S(meanings["Misdirection"]), "contradicted") {
		t.Fatalf("meanings %v", meanings)
	}
	if len(meanings) != len(util.MapOr(vocab["labels"])) {
		t.Fatalf("meanings cover %d of %d labels", len(meanings), len(util.MapOr(vocab["labels"])))
	}
}

func TestSettingsLockOnceAttemptsExistButAttemptsCanGrow(t *testing.T) {
	d := newDemo(t, "0")
	writeJSONFile(t, filepath.Join(d.out(), "runs", "demo-r1", "state.json"), M{"stages": M{"prepare": M{"status": "done"}}})
	base := d.sha()
	if _, err := saveSettings(d.trial, M{"timeout_minutes": 3.0}, base, "user"); err == nil || !strings.Contains(err.Error(), "locked for this output folder") {
		t.Fatalf("locked: %v", err)
	}
	if _, err := saveSettings(d.trial, M{"repetitions": 2.0}, base, "user"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(util.S(util.Get(d.snap(), "locks", "settings")), "Locked for this output folder") {
		t.Fatal("settings lock missing")
	}
}

func TestModelNamesAnAgentCannotTakeAreRefused(t *testing.T) {
	d := newDemo(t, "0")
	base := d.sha()
	for _, bad := range []string{"sonnet 5.5", "--dangerous"} {
		if _, err := saveSettings(d.trial, M{"cell_models": M{"0": bad}}, base, "user"); err == nil || !strings.Contains(err.Error(), "not a model name") {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if _, err := saveSettings(d.trial, M{"cell_models": M{"0": "sonnet"}, "timeout_minutes": 4.0}, base, "user"); err != nil {
		t.Fatal(err)
	}
	entries, _ := readEntries(d.trial, 0)
	notes := util.Strings(last(entries, "settings_changed")["changes"])
	if !util.Contains(notes, "time limit 5 -> 4 min") || !util.Contains(notes, "cell 1 model default -> sonnet") {
		t.Fatalf("notes %v", notes)
	}
	cells := util.Maps(util.Get(d.snap(), "trial", "cells"))
	if !strings.Contains(util.S(cells[0]["model"]), "sonnet") {
		t.Fatalf("cells %v", cells)
	}
	if _, err := saveSettings(d.trial, M{"max_budget_usd": 2.5}, d.sha(), "user"); err != nil {
		t.Fatal(err)
	}
	if _, err := saveSettings(d.trial, M{"max_budget_usd": ""}, d.sha(), "user"); err != nil {
		t.Fatal(err)
	}
	entries, _ = readEntries(d.trial, 0)
	var all []string
	for _, e := range entries {
		if e["kind"] == "settings_changed" {
			all = append(all, util.Strings(e["changes"])...)
		}
	}
	if !util.Contains(all, "budget none -> $2.5") || !util.Contains(all, "budget $2.5 -> none") {
		t.Fatalf("budget notes %v", all)
	}
}

func TestDescribeTexts(t *testing.T) {
	cases := []struct {
		e    M
		want string
	}{
		{M{"kind": "approved", "plan": "abcdef0123456789", "via": "chat", "quote": "go"}, "Approved plan abcdef0 in chat: “go”"},
		{M{"kind": "approved", "plan": "abcdef0123456789", "via": "console"}, "Approved plan abcdef0 in the console"},
		{M{"kind": "job_started", "job": "run", "via": "chat"}, "Started the run (chat)"},
		{M{"kind": "job_started", "job": "stages", "stages": "teardown,render", "run": "demo-r1"}, "Started: Retry task cleanup for demo-r1"},
		{M{"kind": "job_started", "job": "report"}, "Rebuilding the reports (no model calls)"},
		{M{"kind": "job_finished", "job": "run", "exit_code": int64(130)}, "The run was stopped"},
		{M{"kind": "job_finished", "job": "report", "exit_code": int64(1)}, "Rebuilding reports ended with exit 1"},
		{M{"kind": "job_finished", "job": "x"}, "A command ended"},
		{M{"kind": "job_finished", "job": "run", "summary": "finished: demo-r1 succeeded, report ready"}, "The run finished: demo-r1 succeeded, report ready"},
		{M{"kind": "run_again", "mode": "same-folder"}, "Run again: one more attempt in this output folder"},
		{M{"kind": "checked", "status": "not_ready"}, "Readiness: not ready"},
		{M{"kind": "settings_changed", "changes": []any{"a", "b"}}, "Changed settings: a, b"},
		{M{"kind": "start_blocked", "reason": "not ready"}, "Did not start: not ready"},
		{M{"kind": "mystery"}, "mystery"},
		{M{}, "None"},
	}
	for _, c := range cases {
		if got := describe(c.e); got != c.want {
			t.Errorf("describe(%v) = %q, want %q", c.e, got, c.want)
		}
	}
}

func TestDisplayShortensHomeAndPlanIDs(t *testing.T) {
	home := util.Home()
	got := display([]string{"run", filepath.Join(home, "t", "trial.toml"), "--expect-plan", strings.Repeat("ab", 32), "it's"})
	want := "ajx run ~/t/trial.toml --expect-plan abababababab… 'it'\"'\"'s'"
	if got != want {
		t.Fatalf("display %q, want %q", got, want)
	}
}

func TestHasProgressSeesDeclaredMethodsOnly(t *testing.T) {
	if !runner.HasProgress(&demoHarness{}) {
		t.Fatal("declared Progress not seen")
	}
	if runner.HasProgress(&plainHarness{}) {
		t.Fatal("inherited Progress counted as live progress")
	}
	d := newDemo(t, "0")
	items, note := feed(nil, filepath.Join(d.out(), "runs", "x-r1"), 5)
	if len(items) != 0 || note != "The agent for this run is not known yet." {
		t.Fatalf("feed %v %v", items, note)
	}
	rd := filepath.Join(d.out(), "runs", "x-r1")
	writeJSONFile(t, filepath.Join(rd, "run.json"), M{"agent": M{"harness_name": "plain-test"}})
	if _, note := feed(nil, rd, 5); note != "plain-test does not report live progress. The report lists every event after the run." {
		t.Fatalf("note %v", note)
	}
}

// ---------------------------------------------------------------- server

type testServer struct {
	*demo
	s    *server
	done chan error
}

func newTestServer(t *testing.T, pace string) *testServer {
	d := newDemo(t, pace)
	s, err := newServer(d.trial, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	ts := &testServer{demo: d, s: s, done: make(chan error, 1)}
	go func() { ts.done <- s.serve() }()
	t.Cleanup(func() {
		deadline := time.Now().Add(120 * time.Second)
		for s.app.checking.Load() && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		s.shutdown()
		<-ts.done
		for _, cmd := range s.app.children {
			if cmd.Process != nil {
				_ = cmd.Process.Signal(syscall.SIGINT)
			}
		}
		deadline = time.Now().Add(30 * time.Second)
		for s.app.busy() && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
	})
	return ts
}

func (ts *testServer) request(path string, body any, token bool, headers map[string]string) (int, http.Header, []byte) {
	ts.t.Helper()
	var reader io.Reader
	method := "GET"
	if body != nil {
		method = "POST"
		if raw, ok := body.([]byte); ok {
			reader = bytes.NewReader(raw)
		} else {
			data, _ := json.Marshal(body)
			reader = bytes.NewReader(data)
		}
	}
	req, _ := http.NewRequest(method, "http://127.0.0.1:"+py(ts.s.info["port"])+path, reader)
	if token {
		req.Header.Set("X-AJX-Token", util.S(ts.s.info["token"]))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if k == "Host" {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	res, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		ts.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, data
}

func (ts *testServer) state() M {
	ts.t.Helper()
	status, _, raw := ts.request("/api/state", nil, true, nil)
	if status != 200 {
		ts.t.Fatalf("state %d %s", status, raw)
	}
	var out M
	if err := json.Unmarshal(raw, &out); err != nil {
		ts.t.Fatal(err)
	}
	return out
}

func decode(t *testing.T, raw []byte) M {
	var out M
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return out
}

func TestActionsNeedTheKeyAndALocalHostName(t *testing.T) {
	ts := newTestServer(t, "0")
	status, headers, _ := ts.request("/", nil, false, nil)
	if status != 200 || !strings.Contains(headers.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("page %d %v", status, headers)
	}
	if status, _, _ := ts.request("/static/console.js", nil, false, nil); status != 200 {
		t.Fatalf("static %d", status)
	}
	if status, _, _ := ts.request("/api/state", nil, false, nil); status != 403 {
		t.Fatalf("no key %d", status)
	}
	if status, _, _ := ts.request("/api/state", nil, true, map[string]string{"Host": "attacker.example:" + py(ts.s.info["port"])}); status != 403 {
		t.Fatalf("bad host %d", status)
	}
	if got := util.Get(ts.state(), "trial", "id"); got != "console-demo" {
		t.Fatalf("trial id %v", got)
	}
	status, headers, _ = ts.request("/api/session", M{}, true, nil)
	setCookie := headers.Get("Set-Cookie")
	if status != 200 || !strings.Contains(setCookie, "SameSite=Lax") || !strings.Contains(setCookie, "HttpOnly") {
		t.Fatalf("session %d %q", status, setCookie)
	}
	if status, _, _ := ts.request("/api/message", M{"text": "hi"}, true, nil); status != 200 {
		t.Fatalf("message %d", status)
	}
	if status, _, _ := ts.request("/api/nothing", nil, true, nil); status != 404 {
		t.Fatalf("unknown %d", status)
	}
	if status, headers, _ := ts.request("/api/ping", nil, true, nil); status != 200 || headers.Get("Cache-Control") != "no-store" ||
		headers.Get("X-Content-Type-Options") != "nosniff" || headers.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("ping %d %v", status, headers)
	}
}

func TestFilesAreServedOnlyFromTheOutputFolder(t *testing.T) {
	ts := newTestServer(t, "0")
	report := filepath.Join(ts.out(), "runs", "demo-r1", "report.html")
	os.MkdirAll(filepath.Dir(report), 0o755)
	os.WriteFile(report, []byte("<p>report</p>"), 0o644)
	if _, _, body := ts.request("/files/runs/demo-r1/report.html", nil, true, nil); string(body) != "<p>report</p>" {
		t.Fatalf("report %q", body)
	}
	if status, _, _ := ts.request("/files/%2e%2e/%2e%2e/%2e%2e/trial.toml", nil, true, nil); status != 404 {
		t.Fatalf("traversal %d", status)
	}
	if status, _, _ := ts.request("/files/runs/demo-r1/state.unknown", nil, true, nil); status != 404 {
		t.Fatalf("unknown suffix %d", status)
	}
	if status, _, _ := ts.request("/files/%2Fetc%2Fhosts", nil, true, nil); status != 404 {
		t.Fatalf("absolute %d", status)
	}
	logs := filepath.Join(StateDir(ts.trial), "logs")
	os.MkdirAll(logs, 0o755)
	os.WriteFile(filepath.Join(logs, "x.log"), []byte("log line"), 0o644)
	if status, _, body := ts.request("/logs/x.log", nil, true, nil); status != 200 || string(body) != "log line" {
		t.Fatalf("log %d %q", status, body)
	}
	if status, _, _ := ts.request("/logs/..%2F..%2Ftrial.toml", nil, true, nil); status != 404 {
		t.Fatalf("log traversal %d", status)
	}
}

func TestReportsRunSandboxedAndBadRequestsGet400(t *testing.T) {
	ts := newTestServer(t, "0")
	report := filepath.Join(ts.out(), "runs", "demo-r1", "report.html")
	os.MkdirAll(filepath.Dir(report), 0o755)
	os.WriteFile(report, []byte("<p>report</p>"), 0o644)
	_, headers, _ := ts.request("/files/runs/demo-r1/report.html", nil, true, nil)
	if !strings.HasPrefix(headers.Get("Content-Security-Policy"), "sandbox ") {
		t.Fatalf("csp %q", headers.Get("Content-Security-Policy"))
	}
	status, _, raw := ts.request("/api/message", []byte("{not json"), true, nil)
	if status != 400 || decode(t, raw)["error"] != "the request body is not valid JSON" {
		t.Fatalf("bad json %d %s", status, raw)
	}
	status, _, raw = ts.request("/api/message", []byte("[1]"), true, nil)
	if status != 400 || decode(t, raw)["error"] != "expected a JSON object" {
		t.Fatalf("array %d %s", status, raw)
	}
	status, _, raw = ts.request("/api/message", M{"text": "  "}, true, nil)
	if status != 400 || decode(t, raw)["error"] != "write a message first" {
		t.Fatalf("empty message %d %s", status, raw)
	}
}

func TestAStartForAPlanTheUserDidNotSeeIsRefused(t *testing.T) {
	ts := newTestServer(t, "0")
	status, _, raw := ts.request("/api/start", M{"plan": strings.Repeat("0", 64)}, true, nil)
	if status != 409 || !strings.Contains(util.S(decode(t, raw)["error"]), "plan mismatch") {
		t.Fatalf("start %d %s", status, raw)
	}
	if util.Contains(ts.kinds(), "job_started") {
		t.Fatal("a job started")
	}
}

func complete(snap M, count int) bool {
	if util.Get(snap, "process", "state") != "idle" {
		return false
	}
	n := 0
	for _, r := range util.Maps(snap["runs"]) {
		if r["complete"] == true {
			n++
		}
	}
	return n >= count
}

func TestStartInTheConsoleChecksApprovesRunsAndReports(t *testing.T) {
	ts := newTestServer(t, "0")
	plan := util.S(util.Get(ts.state(), "plan", "sha"))
	if status, _, raw := ts.request("/api/start", M{"plan": plan}, true, nil); status != 202 {
		t.Fatalf("start %d %s", status, raw)
	}
	var snap M
	until(t, 60*time.Second, func() bool { // the command is gone a moment before its end is written down
		snap = ts.state()
		return complete(snap, 1) && ts.count("job_finished") == 1
	})
	run := util.Maps(snap["runs"])[0]
	if util.Get(run, "verify", "outcome") != "succeeded" || util.Get(run, "asks", "status") != "ready" ||
		util.Int(util.Get(run, "asks", "count"), 0) != 3 || run["review_status"] != "ready" || util.Get(run, "links", "report") == nil {
		t.Fatalf("run %v", run)
	}
	entries, _ := readEntries(ts.trial, 0)
	for _, kind := range []string{"start_requested", "check_started", "checked", "approved", "job_started", "job_finished"} {
		if last(entries, kind) == nil {
			t.Fatalf("no %s in %v", kind, ts.kinds())
		}
	}
	finished := last(entries, "job_finished")
	if util.Int(finished["exit_code"], -1) != 0 || !strings.HasPrefix(util.S(finished["summary"]), "finished: demo-r1 succeeded, report ready") {
		t.Fatalf("finished %v", finished)
	}
	if last(entries, "approved")["plan"] != plan || last(entries, "approved")["via"] != "console" {
		t.Fatalf("approved %v", last(entries, "approved"))
	}
	started := last(entries, "job_started")
	if !strings.HasPrefix(util.S(started["command"]), "ajx run ") || !strings.Contains(util.S(started["command"]), "--expect-plan "+plan[:12]+"…") {
		t.Fatalf("command %v", started["command"])
	}
	var progress []string
	for _, e := range entries {
		if e["kind"] == "progress" {
			progress = append(progress, util.S(e["text"]))
		}
	}
	for _, want := range []string{"demo-r1: the worker finished", "demo-r1: verification succeeded (1/1 checks passed)",
		"demo-r1: 3 ask(s) extracted", "demo-r1: report ready"} {
		if !util.Contains(progress, want) {
			t.Fatalf("progress %q missing: %v", want, progress)
		}
	}
	view, _ := Since(ts.trial, 0, true)
	if !strings.HasPrefix(util.S(view["headline"]), "1 of 1 attempts finished") {
		t.Fatalf("headline %v", view["headline"])
	}
	vr := util.Maps(view["runs"])[0]
	if !strings.HasSuffix(util.S(util.Get(vr, "files", "report")), "runs/demo-r1/report.html") || util.Int(vr["asks"], 0) != 3 {
		t.Fatalf("since run %v", vr)
	}
	if util.Get(snap, "output", "blocker_kind") != "complete" {
		t.Fatalf("blocker %v", util.Get(snap, "output", "blocker_kind"))
	}
	status, _, raw := ts.request("/api/export", M{"run": "demo-r1"}, true, nil)
	if status != 200 || len(util.List(decode(t, raw)["files"])) != 3 {
		t.Fatalf("export %d %s", status, raw)
	}
	// An exported file the person changed is replaced only after a question about what it holds now.
	asks := filepath.Join(filepath.Dir(ts.trial), "ajx-reports", "orders-cli", "console-demo", "share", "demo-r1", "asks.md")
	addLine := func(line string) {
		data, err := os.ReadFile(asks)
		if err == nil {
			err = os.WriteFile(asks, append(data, line...), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	export := func(replace M) (int, []M) {
		status, _, raw := ts.request("/api/export", M{"run": "demo-r1", "replace": replace}, true, nil)
		return status, util.Maps(decode(t, raw)["changed"])
	}
	if status, _ := export(nil); status != 200 {
		t.Fatalf("second export of untouched files: %d", status)
	}
	addLine("Reviewed by me\n")
	status, changed := export(nil)
	if status != 409 || len(changed) != 1 || changed[0]["name"] != "asks.md" {
		t.Fatalf("export over an edit: %d %v", status, changed)
	}
	addLine("And again\n")
	if status, changed = export(M{"asks.md": changed[0]["sha256"]}); status != 409 || len(changed) != 1 {
		t.Fatalf("export over an edit made after the question: %d %v", status, changed)
	}
	if status, _ = export(M{"asks.md": changed[0]["sha256"]}); status != 200 {
		t.Fatalf("export after the answer: %d", status)
	}
	if data, _ := os.ReadFile(asks); strings.Contains(string(data), "Reviewed by me") {
		t.Fatal("not replaced after the answer")
	}
	status, _, raw = ts.request("/api/stages", M{"run": "demo-r1", "stages": "teardown,render"}, true, nil)
	if status != 200 {
		t.Fatalf("stages %d %s", status, raw)
	}
	until(t, 30*time.Second, func() bool { return util.Get(ts.state(), "process", "state") == "idle" })
	if status, _, raw := ts.request("/api/stages", M{"run": "demo-r1", "stages": "rm -rf"}, true, nil); status != 400 ||
		decode(t, raw)["error"] != "unsupported stage set 'rm -rf'" {
		t.Fatalf("bad stages %d %s", status, raw)
	}
	if status, _, raw := ts.request("/api/report", M{}, true, nil); status != 200 {
		t.Fatalf("report %d %s", status, raw)
	}
	until(t, 30*time.Second, func() bool { return util.Get(ts.state(), "process", "state") == "idle" })
}

func TestStopInterruptsTheWorkerAndTakesTheHandledCleanup(t *testing.T) {
	d := newDemo(t, "8")
	var cmds []*exec.Cmd
	var mu sync.Mutex
	capture := func(cmd *exec.Cmd, entry M) { mu.Lock(); cmds = append(cmds, cmd); mu.Unlock() }
	entry, err := start(d.trial, StartOpts{Actor: "agent", Via: "chat", Quote: "Looks right, go ahead."}, d.plan(), "", capture)
	if err != nil {
		t.Fatal(err)
	}
	if entry["via"] != "chat" {
		t.Fatalf("entry %v", entry)
	}
	t.Cleanup(func() {
		for _, c := range cmds {
			_ = c.Process.Kill()
		}
	})
	until(t, 30*time.Second, func() bool {
		s, _ := Snapshot(d.trial, SnapshotOpts{})
		run := util.Maps(s["runs"])[0]
		return util.Get(run, "execute", "status") == "running" && len(util.List(run["feed"])) > 0
	})
	if got := util.Get(d.snap(), "process", "state"); got != "running" {
		t.Fatalf("state %v", got)
	}
	// Its reports go while the worker works (`git clean -fdx`), and only ajx still has them: the page knows that it has one, and a stop ends that.
	kept := spec.KeptFor(d.out()).Reports()
	if err := errors.Join(os.MkdirAll(kept, 0o700), os.Rename(filepath.Join(d.out(), "runs"), filepath.Join(kept, "runs"))); err != nil {
		t.Fatal(err)
	}
	if run := util.Maps(d.snap()["runs"])[0]; run["current"] != "execute" || run["after_stop"] != false || run["abandoned"] != nil || run["to_start"] != false {
		t.Fatalf("its folder is gone: %v %v %v %v", run["current"], run["after_stop"], run["abandoned"], run["to_start"])
	}
	if _, err := Stop(d.trial, "user"); err != nil {
		t.Fatal(err)
	}
	if _, err := Stop(d.trial, "user"); !isConflict(err) || !strings.Contains(err.Error(), "already stopping") {
		t.Fatalf("second stop: %v", err)
	}
	if got := util.Get(d.snap(), "process", "state"); got != "stopping" {
		t.Fatalf("state %v", got)
	}
	_ = cmds[0].Wait()
	if code := util.ExitCode(cmds[0].ProcessState); code != 130 {
		t.Fatalf("exit %d", code)
	}
	st := readMap(filepath.Join(d.out(), "runs", "demo-r1", "state.json"))
	if util.Get(st, "stages", "execute", "status") != "interrupted" {
		t.Fatalf("state %v", st["stages"])
	}
	if exists(filepath.Join(d.out(), ".lock")) {
		t.Fatal("lock left behind")
	}
	entries, _ := readEntries(d.trial, 0)
	approved := last(entries, "approved")
	if approved["via"] != "chat" || approved["quote"] != "Looks right, go ahead." {
		t.Fatalf("approved %v", approved)
	}
	if last(entries, "stop_requested") == nil {
		t.Fatal("no stop_requested")
	}
	// Nothing reaped this job here: the next view records its end.
	time.Sleep(3100 * time.Millisecond)
	d.snap()
	entries, _ = readEntries(d.trial, 0)
	fin := last(entries, "job_finished")
	if fin == nil || fin["exit_code"] != nil {
		t.Fatalf("job_finished %v", fin)
	}
}

func TestAReusedPidIsNeverTreatedAsTheRun(t *testing.T) {
	d := newDemo(t, "0")
	sleeper := exec.Command("sleep", "60")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() })
	record(d.trial, "user", "job_started", M{"job": "run", "pid": sleeper.Process.Pid, "host": hostname(),
		"command": "ajx run", "log": "none.log"})
	if got := util.Get(d.snap(), "process", "state"); got != "idle" {
		t.Fatalf("state %v", got)
	}
	if _, err := Stop(d.trial, "user"); err == nil || err.Error() != "no run is in progress" {
		t.Fatalf("stop: %v", err)
	}
}

// The page stops a run with parallel above 1 like any other, and of several Stops at once only one
// signal reaches the run: a second one would cut the cleanup short. (The runner of this package's
// tests goes through the attempts in turn; internal/parity stops real parallel runs.)
func TestStopTakesAParallelRunAndSignalsItOnce(t *testing.T) {
	ts := newTestServer(t, "8")
	ts.set("trial", "parallel", 2, 0)
	ts.set("trial", "repetitions", 2, 0)
	if status, _, raw := ts.request("/api/start", M{"plan": util.Get(ts.state(), "plan", "sha")}, true, nil); status != 202 {
		t.Fatalf("start %d %s", status, raw)
	}
	until(t, 60*time.Second, func() bool {
		return util.Get(util.Maps(ts.state()["runs"])[0], "execute", "status") == "running"
	})
	statuses := make(chan int, 4)
	for range cap(statuses) {
		go func() {
			status, _, _ := ts.request("/api/stop", M{}, true, nil)
			statuses <- status
		}()
	}
	count := map[int]int{}
	for range cap(statuses) {
		count[<-statuses]++
	}
	// A refused Stop is 409 while the run stops, 400 when it ended meanwhile (a slow machine).
	if count[200] != 1 || count[409]+count[400] != 3 {
		t.Fatalf("stops %v", count)
	}
	until(t, 30*time.Second, func() bool { return util.Get(ts.state(), "process", "state") == "idle" })
	st := readMap(filepath.Join(ts.out(), "runs", "demo-r1", "state.json"))
	if util.Get(st, "stages", "execute", "status") != "interrupted" {
		t.Fatalf("state %v", st["stages"])
	}
	if exists(filepath.Join(ts.out(), "runs", "demo-r2", "state.json")) || exists(filepath.Join(ts.out(), ".lock")) {
		t.Fatal("a second attempt started, or the lock was left behind")
	}
}

func TestReadinessWarningsOnAnAccountTaskNeedAcceptance(t *testing.T) {
	d := newDemo(t, "0")
	plan := planSha(d.trial, d.spec())
	writePrivate(readinessPath(d.trial), M{"status": "ready", "plan": plan, "checked_at": util.Now(), "steps": []any{M{"name": "validate"}},
		"problems": []any{}, "warnings": []any{"an aws command without --profile acts in the model's account"}, "needs_ack": true, "asks": []any{}, "shell": shellID()})
	var cmds []*exec.Cmd
	capture := func(cmd *exec.Cmd, entry M) { cmds = append(cmds, cmd) }
	if _, err := start(d.trial, StartOpts{Actor: "agent", Via: "chat", Quote: "go"}, &plan, "", capture); err == nil ||
		!strings.Contains(err.Error(), "need your acceptance") {
		t.Fatalf("start: %v", err)
	}
	if got := last(func() []M { e, _ := readEntries(d.trial, 0); return e }(), "start_blocked"); got == nil {
		t.Fatal("no start_blocked")
	}
	if _, err := start(d.trial, StartOpts{Actor: "agent", Via: "chat", Quote: "go, I accept the warning", AcceptWarnings: true},
		&plan, "", capture); err != nil {
		t.Fatal(err)
	}
	_ = cmds[0].Wait()
	if code := util.ExitCode(cmds[0].ProcessState); code != 0 {
		t.Fatalf("exit %d", code)
	}
	entries, _ := readEntries(d.trial, 0)
	accepted := util.Strings(last(entries, "approved")["accepted_warnings"])
	if len(accepted) != 1 || accepted[0] != "an aws command without --profile acts in the model's account" {
		t.Fatalf("accepted %v", accepted)
	}
}

func TestACheckWithWarningsOnAnAccountTaskNeedsAcceptance(t *testing.T) {
	d := newDemo(t, "0")
	d.set("task", "identity_cmd", "aws sts get-caller-identity", 0)
	t.Setenv("AJX_FAKE_DOCTOR", "WARNING the tool shell sets AWS_PROFILE|doctor: 1 PROBLEMS")
	res, err := check(nil, d.trial, "user")
	if err != nil {
		t.Fatal(err)
	}
	if res["status"] != "ready" || res["needs_ack"] != true {
		t.Fatalf("check %v", res)
	}
	if w := util.Strings(res["warnings"]); len(w) != 1 || w[0] != "the tool shell sets AWS_PROFILE" {
		t.Fatalf("warnings %v", w)
	}
	if p := util.Strings(res["problems"]); len(p) != 1 || p[0] != "doctor: 1 PROBLEMS" {
		t.Fatalf("problems %v", p)
	}
	steps := util.Maps(res["steps"])
	if len(steps) != 2 || steps[0]["name"] != "validate" || !strings.HasPrefix(util.S(steps[1]["command"]), "ajx doctor ") {
		t.Fatalf("steps %v", steps)
	}
	view, _ := Since(d.trial, 0, true)
	found := false
	for _, s := range util.Strings(view["do_not"]) {
		if strings.HasPrefix(s, "pass --accept-warnings unless") {
			found = true
		}
	}
	if !found || util.Get(view, "readiness", "warnings_need_acceptance") != true {
		t.Fatalf("do_not %v", view["do_not"])
	}
}

// What READY did not prove is said beside it, and holds no start back.
func TestReadySaysWhatItDidNotProve(t *testing.T) {
	d := newDemo(t, "0")
	t.Setenv("AJX_FAKE_DOCTOR", "READY: the checked prerequisites passed. Not checked: whether the provider accepts the sign-in of codex.")
	res, err := check(nil, d.trial, "user")
	if err != nil || res["status"] != "ready" || res["needs_ack"] != false {
		t.Fatalf("%v %v", res, err)
	}
	view, _ := Since(d.trial, 0, true)
	if note := util.Get(view, "readiness", "note"); note != "Not checked: whether the provider accepts the sign-in of codex." {
		t.Fatalf("note %q", note)
	}
}

// What doctor could not check is never "Ready", on no account and with no
// task account, and a start waits until a person accepts it.
func TestACheckThatCouldNotCheckEverythingNeedsAcceptance(t *testing.T) {
	d := newDemo(t, "0")
	var others []string // one that is said twice is shown once
	for i := range 24 {
		others = append(others, fmt.Sprintf("WARNING other %d", i/2))
	}
	t.Setenv("AJX_FAKE_DOCTOR", strings.Join(others, "|")+"|"+"WARNING NOT CHECKED a: model sign-in. Only the container can answer|NOT FULLY CHECKED: doctor found no fault, but could not settle 1 check(s) here: model sign-in (a).")
	res, err := check(nil, d.trial, "user")
	if err != nil {
		t.Fatal(err)
	}
	if res["status"] != "ready" || res["unchecked"] != true || res["needs_ack"] != true {
		t.Fatalf("check %v", res)
	}
	if w := util.Strings(res["warnings"]); len(w) != 12 || w[0] != "NOT CHECKED a: model sign-in. Only the container can answer" {
		t.Fatalf("warnings %v", w)
	}
	if p := util.Strings(res["problems"]); len(p) != 0 {
		t.Fatalf("an open check is no problem to fix: %v", p)
	}
	entries, _ := readEntries(d.trial, 0)
	if got := describe(last(entries, "checked")); got != "Readiness: not fully checked" {
		t.Fatalf("activity %q", got)
	}
	if _, err := Start(d.trial, StartOpts{Actor: "user", Plan: util.S(res["plan"])}); err == nil || !strings.Contains(err.Error(), "could not check everything") {
		t.Fatalf("start %v", err)
	}
}

func TestRunAgainHereAddsAComparableAttemptAndAFreshFolderStartsOver(t *testing.T) {
	ts := newTestServer(t, "0")
	if status, _, raw := ts.request("/api/start", M{"plan": util.Get(ts.state(), "plan", "sha")}, true, nil); status != 202 {
		t.Fatalf("start %d %s", status, raw)
	}
	until(t, 60*time.Second, func() bool { return complete(ts.state(), 1) })
	first := ts.out()
	view, _ := Since(ts.trial, 0, true)
	foundAgain := false
	for _, s := range util.Strings(view["do_not"]) {
		if strings.Contains(s, "every planned attempt finished") {
			foundAgain = true
		}
	}
	if !foundAgain {
		t.Fatalf("do_not %v", view["do_not"])
	}
	if status, _, raw := ts.request("/api/again", M{"mode": "same-folder", "plan": util.Get(ts.state(), "plan", "sha")}, true, nil); status != 202 {
		t.Fatalf("again %d %s", status, raw)
	}
	var snap M
	until(t, 60*time.Second, func() bool { snap = ts.state(); return complete(snap, 2) && !ts.s.app.checking.Load() })
	var done []string
	for _, r := range util.Maps(snap["runs"]) {
		if r["complete"] == true {
			done = append(done, util.S(r["id"]))
		}
	}
	if strings.Join(done, ",") != "demo-r1,demo-r2" {
		t.Fatalf("complete %v", done)
	}
	if status, _, raw := ts.request("/api/again", M{"mode": "fresh-folder", "plan": util.Get(ts.state(), "plan", "sha")}, true, nil); status != 202 {
		t.Fatalf("again %d %s", status, raw)
	}
	until(t, 60*time.Second, func() bool {
		snap = ts.state()
		n := 0
		for _, r := range util.Maps(snap["runs"]) {
			if r["complete"] == true {
				n++
			}
		}
		return util.Get(snap, "output", "dir") != first && util.Get(snap, "process", "state") == "idle" && n == 1 && !ts.s.app.checking.Load()
	})
	for _, r := range util.Maps(snap["runs"]) {
		if util.Get(r, "verify", "outcome") != "succeeded" {
			t.Fatalf("run %v", r)
		}
	}
	count := map[string]int{}
	for _, k := range ts.kinds() {
		count[k]++
	}
	if count["run_again"] != 2 || count["approved"] != 3 {
		t.Fatalf("kinds %v", count)
	}
	if status, _, raw := ts.request("/api/again", M{"mode": "elsewhere"}, true, nil); status != 400 ||
		decode(t, raw)["error"] != "choose where to run again: same-folder or fresh-folder" {
		t.Fatalf("bad mode %d %s", status, raw)
	}
}

func TestRestartStopsTheRunThenStartsANewAttempt(t *testing.T) {
	ts := newTestServer(t, "8")
	ts.request("/api/start", M{"plan": util.Get(ts.state(), "plan", "sha")}, true, nil)
	until(t, 30*time.Second, func() bool {
		runs := util.Maps(ts.state()["runs"])
		return len(runs) > 0 && len(util.List(runs[0]["feed"])) > 0
	})
	os.Setenv("AJX_DEMO_PACE", "0")
	if status, _, raw := ts.request("/api/restart", M{"mode": "same-folder", "plan": util.Get(ts.state(), "plan", "sha")}, true, nil); status != 202 {
		t.Fatalf("restart %d %s", status, raw)
	}
	var snap M
	until(t, 90*time.Second, func() bool { snap = ts.state(); return complete(snap, 2) && !ts.s.app.checking.Load() })
	runs := util.Maps(snap["runs"])
	if util.Get(runs[0], "execute", "interrupted") != true || util.Get(runs[1], "verify", "outcome") != "succeeded" {
		t.Fatalf("runs %v / %v", runs[0]["execute"], runs[1]["verify"])
	}
	for _, kind := range []string{"restart_requested", "stop_requested", "run_again"} {
		if !util.Contains(ts.kinds(), kind) {
			t.Fatalf("no %s", kind)
		}
	}
}

func TestARestartCanBeTakenBackUntilItsNewAttemptBegins(t *testing.T) {
	ts := newTestServer(t, "8")
	seen := ts.startAndWaitForWork(t)
	again := func() {
		t.Helper()
		ran := ts.count("job_started")
		if status, _, raw := ts.request("/api/again", M{"mode": "same-folder", "plan": *ts.plan()}, true, nil); status != 202 {
			t.Fatalf("again %d %s", status, raw)
		}
		until(t, 60*time.Second, func() bool {
			if ts.count("job_started") <= ran { // asked first: a state from before the start ends with the attempt before
				return false
			}
			runs := util.Maps(ts.state()["runs"])
			return len(util.List(runs[len(runs)-1]["feed"])) > 0
		})
	}
	idle := func() {
		t.Helper()
		until(t, 60*time.Second, func() bool {
			return util.Get(ts.state(), "process", "state") == "idle" && !ts.s.app.checking.Load()
		})
	}
	for i, way := range []string{"restart-back", "stop"} { // Stop says it too: whoever asks for a stop wants no new attempt
		if i > 0 {
			again()
		}
		before := ts.text()
		if status, _, raw := ts.request("/api/restart", M{"mode": "same-folder", "plan": *ts.plan()}, true, nil); status != 202 {
			t.Fatalf("restart of %s %d %s", seen, status, raw)
		}
		if util.Get(ts.state(), "process", "restarting") != true {
			t.Fatal("the page does not say that a restart waits")
		}
		for _, path := range []string{"/api/" + way, "/api/restart-back"} { // pressed twice
			if status, _, raw := ts.request(path, M{}, true, nil); status != 200 {
				t.Fatalf("%s %d %s", path, status, raw)
			}
		}
		if p := util.Map(ts.state()["process"]); p["restarting"] != false || p["restart_taken_back"] != true {
			t.Fatalf("%s: %v", way, p)
		}
		idle()
		snap := ts.state()
		if ts.count("job_started") != i+1 || ts.text() != before || snap["start_dropped"] != nil || snap["start_waits"] != false {
			t.Fatalf("%s: %v", way, ts.kinds())
		}
	}
	again() // the new attempt runs: nothing is left to take back
	if status, _, raw := ts.request("/api/restart-back", M{}, true, nil); status != 409 || !strings.Contains(string(raw), "too late") {
		t.Fatalf("%d %s", status, raw)
	}
	ts.request("/api/stop", M{}, true, nil)
	idle()
}

// plan is the id of the plan on disk now, as a caller names it.
func (d *demo) plan() *string {
	p := planSha(d.trial, d.spec())
	return &p
}

func (d *demo) count(kind string) int {
	n := 0
	for _, k := range d.kinds() {
		if k == kind {
			n++
		}
	}
	return n
}

// changePlan edits the task text behind the page's back, as an agent or an editor does during a run.
func (d *demo) changePlan(t *testing.T) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(filepath.Dir(d.trial), "task-prompt.md"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("ALSO: something the person never read\n"); err != nil {
		t.Fatal(err)
	}
}

func (ts *testServer) startAndWaitForWork(t *testing.T) string {
	t.Helper()
	seen := util.S(util.Get(ts.state(), "plan", "sha"))
	ts.request("/api/start", M{"plan": seen}, true, nil)
	until(t, 30*time.Second, func() bool {
		runs := util.Maps(ts.state()["runs"])
		return len(runs) > 0 && len(util.List(runs[0]["feed"])) > 0
	})
	return seen
}

// The whole press, with a real run: TestParityRestartStartsTheAgentsThePageNamed.
func TestAfterAStopNoAttemptStartsThatThePageDidNotName(t *testing.T) {
	for state, want := range map[string]bool{
		`{"setup_started":false,"stages":{"prepare":{"status":"running","at":"2020-01-01T00:00:01Z"}}}`:                      true,
		`{"setup_started":true,"preflight_made":true,"stages":{"prepare":{"status":"running","at":"2020-01-01T00:00:01Z"}}}`: true,
		`{"setup_started":true,"stages":{"prepare":{"status":"running","at":"2020-01-01T00:00:01Z"}}}`:                       false,
		`{"setup_started":true,"stages":{"prepare":{"status":"done"}}}`:                                                      true,
		`{"setup_started":false,"stages":{"prepare":{"status":"done"}}}`:                                                     true,
		`{"setup_started":false,"stages":{"prepare":{"status":"done"},"execute":{"status":"running"}}}`:                      false,
	} {
		out := t.TempDir()
		var st M
		_ = json.Unmarshal([]byte(state), &st)
		writeJSONFile(t, filepath.Join(out, "runs", "a-r1", "state.json"), st)
		writeJSONFile(t, filepath.Join(out, ".lock"), M{"pid": 1, "host": "another"}) // an ajx is at work on it
		if view := runView(M{}, out, "a-r1", true, 0); view["after_stop"] != want {
			t.Errorf("%s: after_stop %v, abandoned %v", state, view["after_stop"], view["abandoned"])
		}
	}
	d := newDemo(t, "0")
	if _, err := runAgain(d.trial, AgainOpts{Actor: "user", Via: "console", Mode: "same-folder", left: true, told: []string{"demo-r2"}},
		d.plan(), func(cmd *exec.Cmd, _ M) { _ = cmd.Wait() }); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(runDirs(d.out(), nil), ","); got != "demo-r2" {
		t.Fatalf("started %s; the page had named demo-r2", got)
	}
}

func TestRestartWithAChangedPlanIsRefusedBeforeTheRunIsStopped(t *testing.T) {
	for _, mode := range AgainModes {
		t.Run(mode, func(t *testing.T) {
			ts := newTestServer(t, "8")
			seen := ts.startAndWaitForWork(t)
			ts.changePlan(t)
			now := *ts.plan()
			before := ts.text()
			for name, body := range map[string]M{
				"the plan the person saw": {"mode": mode, "plan": seen},
				"no plan":                 {"mode": mode},
				"a null plan":             {"mode": mode, "plan": nil},
				"an empty plan":           {"mode": mode, "plan": ""},
				"a plan id cut too short": {"mode": mode, "plan": now[:6]},
				"accepted warnings":       {"mode": mode, "plan": seen, "accept_warnings": true},
			} {
				status, _, raw := ts.request("/api/restart", body, true, nil)
				msg := util.S(decode(t, raw)["error"])
				if status != 409 || !strings.Contains(msg, "the run goes on") {
					t.Fatalf("%s: restart %d %s", name, status, raw)
				}
				if name == "the plan the person saw" && !(strings.Contains(msg, "Look at the Plan tab, then restart") &&
					strings.Contains(msg, seen[:12]) && strings.Contains(msg, now[:12])) {
					t.Fatalf("the refusal does not say why and what to do: %s", msg)
				}
			}
			if n := ts.count("stop_requested") + ts.count("restart_requested") + ts.count("run_again"); n != 0 {
				t.Fatalf("a refused restart touched the run: %v", ts.kinds())
			}
			if got := util.Get(ts.state(), "process", "state"); got != "running" {
				t.Fatalf("the run did not go on: %v", got)
			}
			if ts.count("approved") != 1 || ts.text() != before {
				t.Fatalf("a refused restart approved or changed something: %v", ts.kinds())
			}
			// After a look at the Plan tab the page names the new plan, and the restart goes through.
			os.Setenv("AJX_DEMO_PACE", "0")
			status, _, raw := ts.request("/api/restart", M{"mode": mode, "plan": now[:12]}, true, nil)
			if mode == "same-folder" {
				// This folder's attempts ran another task text: also refused before the stop.
				if status != 400 || !strings.Contains(string(raw), "the run goes on") || ts.count("stop_requested") != 0 {
					t.Fatalf("restart here with a changed task %d %s", status, raw)
				}
				return
			}
			if status != 202 {
				t.Fatalf("restart with the plan on disk %d %s", status, raw)
			}
			until(t, 90*time.Second, func() bool {
				return ts.count("job_started") == 2 && util.Get(ts.state(), "process", "state") == "idle" && !ts.s.app.checking.Load()
			})
		})
	}
}

func TestAPlanThatChangesWhileRestartWaitsIsNeverApprovedOrRun(t *testing.T) {
	for _, mode := range AgainModes {
		t.Run(mode, func(t *testing.T) {
			ts := newTestServer(t, "8")
			seen := ts.startAndWaitForWork(t)
			if status, _, raw := ts.request("/api/restart", M{"mode": mode, "plan": seen}, true, nil); status != 202 {
				t.Fatalf("restart %d %s", status, raw)
			}
			ts.changePlan(t) // the old run is still cleaning up
			before := ts.text()
			until(t, 90*time.Second, func() bool {
				return util.Get(ts.state(), "process", "state") == "idle" && !ts.s.app.checking.Load()
			})
			if ts.count("approved") != 1 || ts.count("job_started") != 1 || ts.count("run_again") != 0 || ts.text() != before {
				t.Fatalf("the changed plan was approved, started or set up: %v", ts.kinds())
			}
			entries, _ := readEntries(ts.trial, 0)
			blocked := last(entries, "start_blocked")
			if blocked == nil || !strings.Contains(util.S(blocked["reason"]), "plan mismatch") {
				t.Fatalf("no line says why the new attempt did not start: %v", ts.kinds())
			}
		})
	}
}

func TestARequestThatStartsARunMustNameThePlan(t *testing.T) {
	ts := newTestServer(t, "0")
	before := ts.text()
	for _, c := range []struct {
		path string
		body M
	}{
		{"/api/start", M{}},
		{"/api/start", M{"plan": nil, "accept_warnings": true}},
		{"/api/again", M{"mode": "fresh-folder"}},
		{"/api/again", M{"mode": "same-folder"}},
		{"/api/again", M{"mode": "fresh-folder", "plan": (*ts.plan())[:6]}},
		{"/api/again", M{"mode": "fresh-folder", "plan": strings.Repeat("0", 64)}},
	} {
		status, _, raw := ts.request(c.path, c.body, true, nil)
		if status != 409 || !strings.Contains(util.S(decode(t, raw)["error"]), "plan mismatch") {
			t.Fatalf("%s %v: %d %s", c.path, c.body, status, raw)
		}
	}
	for _, mode := range AgainModes {
		if _, err := runAgain(ts.trial, AgainOpts{Actor: "agent", Via: "chat", Mode: mode}, nil, nil); !isConflict(err) {
			t.Fatalf("run again with no plan: %v", err)
		}
	}
	if _, err := start(ts.trial, StartOpts{Actor: "agent", Via: "chat"}, nil, "", nil); !isConflict(err) {
		t.Fatalf("start with no plan: %v", err)
	}
	if ts.text() != before || ts.count("approved")+ts.count("job_started")+ts.count("run_again")+ts.count("fresh_output") != 0 {
		t.Fatalf("a request that named no plan changed something: %v", ts.kinds())
	}
	if ts.count("start_blocked") != 3 {
		t.Fatalf("each refused agent start leaves one line: %v", ts.kinds())
	}
}

func TestRunAgainStartsOnlyThePlanNamedPlusItsOwnEdit(t *testing.T) {
	d := newDemo(t, "0")
	_, file, rest, err := planParts(d.trial, d.spec())
	if err != nil {
		t.Fatal(err)
	}
	d.changePlan(t)
	_, file2, rest2, _ := planParts(d.trial, d.spec())
	if file2 != file || rest2 == rest {
		t.Fatalf("a changed task must change only the rest: %v %v", file2 == file, rest2 == rest)
	}
	d.set("trial", "repetitions", int64(2), 0)
	_, file3, rest3, _ := planParts(d.trial, d.spec())
	if file3 == file2 || rest3 != rest2 || file3 != d.sha() {
		t.Fatalf("a changed trial file must change only the file half: %v %v", file3 == file2, rest3 == rest2)
	}
	// The new attempt is started for exactly the id of what run again left on disk.
	var cmds []*exec.Cmd
	entry, err := runAgain(d.trial, AgainOpts{Actor: "agent", Via: "chat", Mode: "fresh-folder"}, d.plan(),
		func(cmd *exec.Cmd, entry M) { cmds = append(cmds, cmd) })
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range cmds {
		_ = cmd.Wait()
	}
	entries, _ := readEntries(d.trial, 0)
	if got := util.S(last(entries, "approved")["plan"]); got != *d.plan() || !strings.HasPrefix(got, util.S(entry["plan"])) {
		t.Fatalf("approved %s, on disk %s, started %v", got, *d.plan(), entry["plan"])
	}
}

func TestRestartRefusesAPlanTooLargeToApproveBeforeTheStop(t *testing.T) {
	d := newDemo(t, "0")
	fixture := util.S(util.Get(d.spec(), "task", "fixture_dir"))
	for i := 0; i < 2001; i++ {
		if err := os.WriteFile(filepath.Join(fixture, fmt.Sprintf("f%04d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := start(d.trial, StartOpts{Actor: "agent", Via: "chat", Quote: "go"}, d.plan(), "", nil); err == nil ||
		!strings.Contains(err.Error(), "too large to fingerprint") || d.count("approved")+d.count("job_started") != 0 {
		t.Fatalf("start: %v %v", err, d.kinds())
	}
	for _, mode := range AgainModes {
		if _, err := runAgain(d.trial, AgainOpts{Actor: "agent", Via: "chat", Mode: mode}, d.plan(), nil); err == nil ||
			!strings.Contains(err.Error(), "too large to fingerprint") || d.count("approved")+d.count("run_again")+d.count("job_started") != 0 {
			t.Fatalf("run again %s: %v %v", mode, err, d.kinds())
		}
		if _, _, _, err := againPreflight(d.trial, mode, d.plan()); err == nil || !strings.Contains(err.Error(), "too large to fingerprint") {
			t.Fatalf("%s: %v", mode, err)
		}
		err := restartPreflight(d.trial, d.spec(), mode, d.plan())
		if err == nil || !strings.Contains(err.Error(), "the run goes on") || !strings.Contains(err.Error(), "too large to fingerprint") {
			t.Fatalf("%s restart: %v", mode, err)
		}
	}
}

func TestShutdownStopsTheServerButNotRuns(t *testing.T) {
	d := newDemo(t, "0")
	s, err := newServer(d.trial, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		err := s.serve()
		s.finish()
		done <- err
	}()
	ts := &testServer{demo: d, s: s}
	status, _, raw := ts.request("/api/shutdown", M{}, true, nil)
	if status != 200 || !strings.Contains(util.S(decode(t, raw)["reopen"]), "ajx console open") {
		t.Fatalf("shutdown %d %s", status, raw)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("server kept running")
	}
	if exists(serverPath(d.trial)) {
		t.Fatal("server.json left behind")
	}
	k := d.kinds()
	if k[len(k)-1] != "console_stopped" || !util.Contains(k, "shutdown_requested") {
		t.Fatalf("kinds %v", k)
	}
}

func TestIdleServersStopThemselves(t *testing.T) {
	d := newDemo(t, "0")
	done := make(chan error, 1)
	go func() { done <- Serve(d.trial, ServeOpts{Idle: 300 * time.Millisecond, Announce: func(string) {}}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("idle server kept running")
	}
}

// ---------------------------------------------------------------- background consoles

func TestOpenReusesTheBackgroundServerAndStopEndsIt(t *testing.T) {
	d := newDemo(t, "0")
	first, err := OpenConsole(d.trial, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			StopConsole(d.trial)
		}
	})
	if first["started"] != true {
		t.Fatalf("first %v", first)
	}
	again, err := OpenConsole(filepath.Dir(d.trial), OpenOpts{})
	if err != nil || again["pid"] != first["pid"] || again["started"] != nil {
		t.Fatalf("again %v %v", again, err)
	}
	if info := ServerInfo(filepath.Dir(d.trial)); info == nil || info["pid"] != first["pid"] {
		t.Fatalf("server info %v", info)
	}
	found := false
	for _, c := range mustList(t) {
		if c["pid"] == first["pid"] {
			found = c["url"] == first["url"] && c["trial"] == d.trial
		}
	}
	if !found {
		t.Fatalf("list %v", mustList(t))
	}
	view, _ := Since(d.trial, 0, false)
	if util.Get(view, "console", "running") != true || !strings.HasSuffix(util.S(util.Get(view, "console", "results_url")), "&tab=results") {
		t.Fatalf("since console %v", view["console"])
	}
	ok, err := StopConsole(d.trial)
	stopped = true
	if err != nil || !ok {
		t.Fatalf("stop %v %v", ok, err)
	}
	if ServerInfo(d.trial) != nil {
		t.Fatal("server still answers")
	}
	if ok, _ := StopConsole(d.trial); ok {
		t.Fatal("second stop found a server")
	}
}

func TestStopAllStopsEveryConsoleServerAndNoRun(t *testing.T) {
	tmp := t.TempDir()
	var trials []string
	var pids []int
	for _, name := range []string{"one", "two"} {
		trial, err := CopyDemo(filepath.Join(tmp, name), false)
		if err != nil {
			t.Fatal(err)
		}
		info, err := OpenConsole(trial, OpenOpts{})
		if err != nil {
			t.Fatal(err)
		}
		trials = append(trials, trial)
		pids = append(pids, util.Int(info["pid"], 0))
	}
	var ours []M
	for _, c := range mustList(t) {
		for _, p := range pids {
			if c["pid"] == p {
				ours = append(ours, c)
			}
		}
	}
	if len(ours) != 2 {
		t.Fatalf("ours %v", ours)
	}
	saved := listConsoles
	listConsoles = func() ([]M, error) { return ours, nil } // never touch consoles outside the test
	defer func() { listConsoles = saved }()
	told := 0
	before := func(consoles []M) {
		told = len(consoles)
		for _, trial := range trials {
			if ServerInfo(trial) == nil {
				t.Errorf("%s was stopped before the list was given", trial)
			}
		}
	}
	results := mustStopAll(t, before)
	if len(results) != 2 || results[0].Outcome != "stopped" || results[1].Outcome != "stopped" || told != 2 {
		t.Fatalf("results %+v, told of %d", results, told)
	}
	for _, trial := range trials {
		if ServerInfo(trial) != nil {
			t.Fatalf("%s still running", trial)
		}
	}
}

func TestCopyDemoRefusesANonEmptyFolder(t *testing.T) {
	tmp := t.TempDir()
	dest := filepath.Join(tmp, "d")
	trial, err := CopyDemo(dest, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"trial.toml", "task-prompt.md", "fixture/orders.json", "plugins/console_demo.py", "expected.csv"} {
		if !isFile(filepath.Join(dest, rel)) {
			t.Fatalf("missing %s", rel)
		}
	}
	if exists(filepath.Join(dest, "plugins", "__pycache__")) || exists(filepath.Join(dest, StateDirName)) {
		t.Fatal("copied caches or console state")
	}
	if _, err := CopyDemo(dest, false); err == nil || !strings.HasSuffix(err.Error(), "is not empty; choose a new folder or pass --force") {
		t.Fatalf("refusal: %v", err)
	}
	if again, err := CopyDemo(dest, true); err != nil || again != trial {
		t.Fatalf("force: %v %v", again, err)
	}
}

// An attempt that was killed keeps a worker owner alive, with its control
// folder in the temporary folder, until a later start resumes it. A fresh
// output folder leaves that attempt behind for good, so the switch releases
// each one first, through the attempt's own launch record and nothing else.
func TestAFreshOutputFolderReleasesWhatAKilledAttemptLeft(t *testing.T) {
	d := newDemo(t, "0")
	out := d.out()
	attempt := func(run string, state M) string {
		dir := filepath.Join(out, "runs", run)
		record := filepath.Join(dir, "execute.process.json")
		writeJSONFile(t, record, M{})
		if state != nil {
			writeJSONFile(t, filepath.Join(dir, "state.json"), state)
		}
		return record
	}
	// Its folder was moved since: the place record says that it is still the same one.
	launched := func(run string) M {
		was := "/where/the/folder/was/before/it/moved"
		dir := filepath.Join(out, "runs", run)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		dev, ino := util.FileID(dir)
		return M{"execute": M{"process_record": was + "/execute.process.json"}, "place": M{"run_dir": was, "dev": dev, "ino": ino}}
	}
	var want []string
	for _, run := range []string{"demo-r1", "demo-r2"} {
		want = append(want, attempt(run, launched(run)))
	}
	// Not an attempt of this folder: a record with no state beside it (a copy
	// of another trial's record, say), and one whose state never launched a worker.
	attempt("copied", nil)
	attempt("never-launched", M{"stages": M{"prepare": M{"status": "done"}}})
	writeJSONFile(t, filepath.Join(out, "runs", "demo-r1", "other.process.json"), M{})
	writeJSONFile(t, filepath.Join(filepath.Dir(out), "execute.process.json"), M{})
	var mu sync.Mutex
	var got []string
	// An owner that cannot be reached takes seconds, so the attempts are
	// released side by side: each release here waits until both are under way.
	both, alone := make(chan struct{}), false
	saved := stopRecorded
	stopRecorded = func(path string) error {
		mu.Lock()
		got = append(got, path)
		if len(got) == len(want) {
			close(both)
		}
		mu.Unlock()
		select {
		case <-both:
		case <-time.After(10 * time.Second):
			mu.Lock()
			alone = true
			mu.Unlock()
		}
		return os.ErrNotExist
	}
	defer func() { stopRecorded = saved }()
	// A switch that is refused changes nothing, so it releases nothing.
	if _, err := freshOutput(d.trial, "not-the-file-on-disk", "user"); err == nil {
		t.Fatal("a stale base was accepted")
	}
	if len(got) != 0 {
		t.Fatalf("a refused switch released %v", got)
	}
	if _, err := freshOutput(d.trial, d.sha(), "user"); err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("released %v, want %v", got, want)
	}
	if alone {
		t.Fatal("the attempts were released one after another")
	}
}

// A demo run killed halfway must leave nothing in the system's temporary
// folder, so a copy keeps its attempts' workspaces inside itself.
func TestTheDemoCopyKeepsItsWorkspacesInItsOwnFolder(t *testing.T) {
	dest := filepath.Join(resolvePath(t.TempDir()), "my demo")
	for _, force := range []bool{false, true} {
		trial, err := CopyDemo(dest, force)
		if err != nil {
			t.Fatal(err)
		}
		sp, problem := load(trial)
		if problem != "" {
			t.Fatal(problem)
		}
		if got, want := util.S(util.Get(sp, "trial", "workspace_root")), filepath.Join(dest, ".ajx-workspaces"); got != want {
			t.Fatalf("force=%v: workspace_root = %q, want %q", force, got, want)
		}
	}
}

// A restart stops the working run after this: what a start would refuse is asked before.
func TestRunAgainInTheProjectIsRefusedBeforeAnythingStops(t *testing.T) {
	d := newDemo(t, "0")
	if err := os.Mkdir(filepath.Join(d.tmp, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, mode := range AgainModes {
		if _, _, _, err := againPreflight(d.trial, mode, d.plan()); err == nil || !strings.Contains(err.Error(), "is inside the git repository "+d.tmp) {
			t.Errorf("%s: %v", mode, err)
		}
	}
}

func TestRunAgainWithoutAVariableOfTheSignInIsRefusedBeforeAnythingStops(t *testing.T) {
	d := newDemo(t, "0")
	text, err := os.ReadFile(d.trial)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AJX_T_NOT_SET", "")
	changed := strings.Replace(string(text), "[[cells]]\n", "[[cells]]\nauth = \"k\"\n", 1) + "\n[auth.k]\ntype = \"inherit\"\nenv = { ACCOUNT = \"${AJX_T_NOT_SET}\" }\n"
	if err := os.WriteFile(d.trial, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range AgainModes {
		if _, _, _, err := againPreflight(d.trial, mode, d.plan()); err == nil || !strings.Contains(err.Error(), "auth k has no value for AJX_T_NOT_SET") {
			t.Errorf("%s: %v", mode, err)
		}
	}
}

func TestTrialFileAndShort(t *testing.T) {
	d := newDemo(t, "0")
	if got, err := TrialFile(filepath.Dir(d.trial)); err != nil || got != d.trial {
		t.Fatalf("TrialFile(dir) %v %v", got, err)
	}
	if _, err := TrialFile(filepath.Join(d.tmp, "nope")); !isConsoleErr(err) || !strings.HasPrefix(err.Error(), "trial file not found: ") {
		t.Fatalf("missing: %v", err)
	}
	home := util.Home()
	if Short(home) != "~" || Short(filepath.Join(home, "x")) != "~/x" || Short("/elsewhere") != "/elsewhere" || Short(home+"x") != home+"x" {
		t.Fatal("Short")
	}
	st, err := os.Stat(StateDir(d.trial))
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("state dir %v %v", st, err)
	}
	writePrivate(serverPath(d.trial), M{"pid": 1})
	if st, _ := os.Stat(serverPath(d.trial)); st.Mode().Perm() != 0o600 {
		t.Fatalf("server.json mode %v", st.Mode())
	}
}

// The console offers "Retry task cleanup" for a cleanup that was cut, and no longer once it is ok.
func TestRecoveryOffersCleanupRetryAfterAnInterruptedCleanup(t *testing.T) {
	cut := recovery("", "demo-r1", M{"teardown": M{"status": "interrupted"}}, "unfinished", nil)
	if len(cut) != 1 || cut[0].(M)["stages"] != "teardown,render" || cut[0].(M)["label"] != "Retry task cleanup" ||
		cut[0].(M)["command"] != "ajx run <trial> --runs demo-r1 --stages teardown,render" {
		t.Fatalf("%v", cut)
	}
	kept := recovery("", "demo-r1", M{"teardown": M{"status": "interrupted"}}, "unfinished", M{"status": "deferred_teardown", "confirmed": false})
	if len(kept) != 1 || kept[0].(M)["stages"] != "teardown,release,render,archive" {
		t.Fatalf("%v", kept)
	}
	left := recovery("", "demo-r1", M{"teardown": M{"status": "interrupted"}}, "unfinished", M{"status": "failed", "confirmed": false, "name": "ajx-box"})
	if len(left) != 1 || left[0].(M)["stages"] != "release,render" || left[0].(M)["why"] != "Container ajx-box was not confirmed removed and may still run." {
		t.Fatalf("%v", left)
	}
	if gone := recovery("", "demo-r1", M{"teardown": M{"status": "interrupted"}}, "unfinished",
		M{"status": "released", "confirmed": true, "teardown_repeatable": false}); len(gone) != 0 {
		t.Fatalf("a teardown whose container is removed cannot be retried: %v", gone)
	}
	if live := recovery("", "demo-r1", M{"teardown": M{"status": "running"}}, "unfinished", nil); len(live) != 0 {
		t.Fatalf("a cleanup that is still running needs no retry: %v", live)
	}
	if done := recovery("", "demo-r1", M{"teardown": M{"status": "done"}}, "ok", nil); len(done) != 0 {
		t.Fatalf("%v", done)
	}
}

// attemptBytes is every file under dir with its content, for a byte-for-byte comparison.
func attemptBytes(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		b.WriteString(p + "\x00" + string(data) + "\x00")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A button on one attempt acts on that attempt only: the page names the
// exact command and every model call it can make, the server starts that
// command, and the other attempt's files stay byte for byte the same.
// The button of an attempt shows why its last try did not start, whole, until something newer happened.
func TestARecoveryButtonSaysWhyItsLastTryDidNotStart(t *testing.T) {
	const why = "did not start: demo-r1: put them back:\n  mkdir /a"
	job := func(n int, run string) M {
		return M{"n": n, "kind": "job_started", "job": "stages", "run": run, "stages": "teardown,render"}
	}
	end := func(n int, summary string) M {
		return M{"n": n + 1, "at": "2026-01-02T00:00:05.000Z", "kind": "job_finished", "job": "stages", "job_n": n, "summary": summary}
	}
	for name, c := range map[string]struct {
		entries []M
		ran     string
		want    any
	}{
		"refused":            {[]M{job(1, "demo-r1"), end(1, why)}, "2026-01-02T00:00:01.000Z", why},
		"another attempt":    {[]M{job(1, "demo-r2"), end(1, why)}, "2026-01-02T00:00:01.000Z", nil},
		"it ran":             {[]M{job(1, "demo-r1"), end(1, "finished")}, "2026-01-02T00:00:01.000Z", nil},
		"a new try":          {[]M{job(1, "demo-r1"), end(1, why), job(3, "demo-r1")}, "2026-01-02T00:00:01.000Z", nil},
		"it ran in a shell":  {[]M{job(1, "demo-r1"), end(1, why)}, "2026-01-02T00:00:09.000Z", nil},
		"no start on record": {[]M{end(1, why)}, "2026-01-02T00:00:01.000Z", nil},
	} {
		runs := []M{{"id": "demo-r1", "stages": []any{M{"name": "teardown", "at": c.ran}}, "recovery": []any{M{"stages": "teardown,render"}, M{"stages": "extract,measure,render"}}}}
		lastTries(runs, c.entries)
		buttons := util.Maps(runs[0]["recovery"])
		if got := util.Get(buttons[0], "last_try", "text"); got != c.want || buttons[1]["last_try"] != nil {
			t.Errorf("%s: %v, want %v; the other button %v", name, got, c.want, buttons[1])
		}
	}
	long := "did not start: " + strings.Repeat("x", 5000)
	if got := util.S(entryView(end(1, long), nil, nil)["text"]); !strings.HasSuffix(got, long) {
		t.Errorf("Activity cut it: %d", len(got))
	}
	d := newDemo(t, "0") // and what the agent reads
	record(d.trial, "console", "job_finished", M{"job": "stages", "summary": long})
	doc, err := Since(d.trial, 0, false)
	if err != nil || !strings.Contains(util.Compact(doc["changes"]), long) {
		t.Errorf("console since cut it: %v", err)
	}
}

func TestARecoveryButtonActsOnItsAttemptOnly(t *testing.T) {
	ts := newTestServer(t, "0")
	ts.set("trial", "repetitions", 2, 0)
	if status, _, raw := ts.request("/api/start", M{"plan": util.S(util.Get(ts.state(), "plan", "sha"))}, true, nil); status != 202 {
		t.Fatalf("start %d %s", status, raw)
	}
	until(t, 60*time.Second, func() bool { return complete(ts.state(), 2) })
	statePath := filepath.Join(ts.out(), "runs", "demo-r1", "state.json")
	st := readMap(statePath)
	util.MapOr(util.MapOr(st["stages"])["extract"])["status"] = "error" // the analysis failed: the page offers the button
	writeJSONFile(t, statePath, st)

	var rec []M
	for _, r := range util.Maps(ts.state()["runs"]) {
		if r["id"] == "demo-r1" {
			rec = util.Maps(r["recovery"])
		}
	}
	if len(rec) != 1 || rec[0]["stages"] != "extract,measure,render" ||
		rec[0]["command"] != "ajx run <trial> --runs demo-r1 --stages extract,measure,render" ||
		rec[0]["confirm"] != "Re-run the analysis for attempt demo-r1 only?\n\n- 1 reporter model call for this attempt.\n"+
			"- 1 more to group the asks across all 2 attempts again (the matrix synthesis), when two or more attempts have asks.\n\n"+
			"At most 2 model calls. The other attempts' files are not changed." {
		t.Fatalf("recovery %v", rec)
	}
	if got := analysisConfirm("demo-r1", 1); got != "Re-run the analysis for attempt demo-r1?\n\n1 reporter model call." {
		t.Fatalf("confirm for a single attempt: %q", got)
	}

	other := filepath.Join(ts.out(), "runs", "demo-r2")
	for _, set := range []string{"extract,measure,render", "teardown,render"} {
		before := attemptBytes(t, other)
		if status, _, raw := ts.request("/api/stages", M{"run": "demo-r1", "stages": set}, true, nil); status != 200 {
			t.Fatalf("stages %s: %d %s", set, status, raw)
		}
		until(t, 30*time.Second, func() bool { return util.Get(ts.state(), "process", "state") == "idle" })
		entries, _ := readEntries(ts.trial, 0)
		started := last(entries, "job_started")
		if want := "--runs demo-r1 --stages " + set; !strings.HasSuffix(util.S(started["command"]), want) || started["run"] != "demo-r1" {
			t.Fatalf("command %v, want it to end with %q", started["command"], want)
		}
		if attemptBytes(t, other) != before {
			t.Fatalf("%s for demo-r1 changed the files of demo-r2", set)
		}
	}
	if got := util.Get(readMap(statePath), "stages", "extract", "status"); got != "done" {
		t.Fatalf("demo-r1 extract %v", got)
	}
	// an attempt that is not there is refused before anything starts
	if status, _, raw := ts.request("/api/stages", M{"run": "demo-r9", "stages": "teardown,render"}, true, nil); status != 400 ||
		decode(t, raw)["error"] != "run 'demo-r9' not found" {
		t.Fatalf("unknown attempt %d %s", status, raw)
	}
}

// A start that was refused is never told as a run that finished, also when no
// exit code was seen; the reason stands in the sentence. An error after the
// work is told as an error, with what the attempts left.
func TestARefusedStartIsNotAFinishedRun(t *testing.T) {
	d := newDemo(t, "0")
	const why = "ajx did not write /o/index.html and will not replace it: use another output folder or file path, or move it away"
	for _, c := range []struct {
		log  string
		code any
		want string
	}{
		{"trial file error: " + why + "\n", nil, "did not start: " + why},
		{"trial file error: " + why + "\n", 2, "did not start: " + why},
		{"locked: another ajx (pid 1) is running this matrix; stop it or wait\n", nil, "did not start: another ajx (pid 1) is running this matrix; stop it or wait"},
		{"[10:00:00] [demo-r1] stage prepare: running\n" + strings.Repeat("x\n", 20000) + "trial file error: " + why + "\n", 2, "ended with an error: " + why},
		{"[10:00:00] [demo-r1] stage prepare: running\nall ok\n", nil, "finished"},
		{"", nil, "finished"},
		{"[10:00:00] [demo-r1] stage prepare: running\nlocked: printed by a tool\n", 0, "finished"},
		{"[10:00:00] [demo-r1] stage prepare: running\ncleanup unconfirmed: the worker may be alive\n", nil, "ended with an error: the worker may be alive"},
		{"trial file error\n", 2, "did not start: ajx refused it (see the log)"},
		{"trial file error: demo-r1: put them back:\n  mkdir /a && cp -a " + strings.Repeat("/long", 800) + " /a\nthen go on\n", 2,
			"did not start: demo-r1: put them back:\n  mkdir /a && cp -a " + strings.Repeat("/long", 800) + " /a\nthen go on"},
		{"locked: old words\n[10:00:00] [demo-r1] stage prepare: running\nall ok\n", nil, "finished"},
		{"[10:00:00] [demo-r1] stage execute: running\najx: interrupted. Captured evidence is kept\n", 130, "was stopped; the evidence so far is kept"},
	} {
		os.MkdirAll(filepath.Join(StateDir(d.trial), "logs"), 0o755)
		if err := os.WriteFile(filepath.Join(StateDir(d.trial), "logs", "r.log"), []byte(c.log), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := jobSummary(d.trial, "run", c.code, "r.log"); got != c.want {
			t.Errorf("exit %v, log %.60q: %q, want %q", c.code, c.log, got, c.want)
		}
	}
	// A start asks before it launches anything.
	page := filepath.Join(d.out(), "index.html")
	os.MkdirAll(d.out(), 0o755)
	os.WriteFile(page, []byte("mine"), 0o644)
	if _, err := Start(d.trial, StartOpts{Actor: "user", Via: "page", Plan: util.S(util.Get(d.snap(), "plan", "sha"))}); err == nil || !strings.Contains(err.Error(), "ajx did not write "+page) {
		t.Fatalf("start: %v", err)
	}
	if err := PreflightStart(d.trial, util.S(util.Get(d.snap(), "plan", "sha"))); err == nil {
		t.Fatal("a start asked from chat was not refused")
	}
	if got := strings.Count(strings.Join(d.kinds(), " "), "start_blocked"); got != 2 {
		t.Fatalf("each refused start leaves a line: %v", d.kinds())
	}
	for _, kind := range d.kinds() {
		if kind == "job_started" || kind == "check_started" {
			t.Fatalf("something ran: %v", d.kinds())
		}
	}
	// Run again in this folder is refused before the trial file is edited, Restart before the run is stopped.
	text := d.text()
	if _, err := RunAgain(d.trial, AgainOpts{Mode: "same-folder", Actor: "user", Via: "page", Plan: planSha(d.trial, d.spec())}); err == nil ||
		!strings.Contains(err.Error(), "ajx did not write "+page) || d.text() != text {
		t.Fatalf("run again: %v, trial file edited: %v", err, d.text() != text)
	}
	if err := restartPreflight(d.trial, d.spec(), "same-folder", d.plan()); err == nil ||
		!strings.Contains(err.Error(), "the run goes on: ajx did not write "+page) {
		t.Fatalf("restart: %v", err)
	}
	if err := restartPreflight(d.trial, d.spec(), "fresh-folder", d.plan()); err != nil {
		t.Fatalf("a fresh folder is not held up: %v", err)
	}
	// So is a folder that the attempt asked for would find under its name.
	os.Remove(page)
	os.MkdirAll(filepath.Join(d.out(), "runs", "demo-r2"), 0o755)
	os.WriteFile(filepath.Join(d.out(), "runs", "demo-r2", "notes.txt"), []byte("mine"), 0o644)
	if err := restartPreflight(d.trial, d.spec(), "same-folder", d.plan()); err == nil || !strings.Contains(err.Error(), "demo-r2: state.json is missing") {
		t.Fatalf("restart: %v", err)
	}
}

// The trial file is edited, broken or deleted while a run started in a terminal goes on: the console
// still sees that run and stops it, and never takes another trial's run for this one's.
func TestARunIsSeenAndStoppedWhateverTheTrialFileSays(t *testing.T) {
	for _, output := range []string{"", "far/away"} {
		t.Run("output "+output, func(t *testing.T) {
			d := newDemo(t, "0")
			if output != "" {
				d.set("trial", "output_dir", filepath.Join(d.tmp, output), 0)
			}
			out, sleeper := d.terminalRun(d.trial)
			_, _ = Snapshot(d.trial, SnapshotOpts{}) // a console has looked once
			text := d.text()
			edit := func(key, value string) string {
				s, err := SetValue(text, "trial", key, value, 0)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			for name, broken := range map[string]string{
				"broken": strings.Replace(text, "[trial]", "[trial", 1), "half saved": text[:strings.Index(text, "id =")+6], "empty": "",
				"other id": edit("id", "other"), "other folder": edit("output_dir", "elsewhere"), "deleted": "-",
			} {
				d.write(broken)
				if name == "deleted" {
					_ = os.Remove(d.trial)
				}
				s := d.snap()
				if got, _ := intOf(util.Get(s, "process", "pid")); util.Get(s, "process", "state") != "running" || got != sleeper.Process.Pid {
					t.Errorf("%s: process %v", name, s["process"])
				}
				if util.Get(s, "output", "dir") != out || len(util.Maps(s["runs"])) == 0 || util.Maps(s["runs"])[0]["id"] != "demo-r1" {
					t.Errorf("%s: output %v", name, util.Get(s, "output", "dir"))
				}
				if has := util.Truthy(util.Get(s, "trial", "error")); has == strings.HasPrefix(name, "other") {
					t.Errorf("%s: trial error %v", name, util.Get(s, "trial", "error"))
				}
				if since, err := Since(d.trial, 0, false); err != nil || !strings.HasPrefix(util.S(since["headline"]), "A run is in progress") {
					t.Errorf("%s: since %v %v", name, since["headline"], err)
				}
			}
			// Ctrl-Z in the run's terminal: the page says it, and Stop wakes the run.
			_ = sleeper.Process.Signal(syscall.SIGSTOP)
			until(t, 10*time.Second, func() bool { return util.Get(d.snap(), "process", "paused") == true })
			if since, err := Since(d.trial, 0, false); err != nil || !strings.Contains(util.S(since["headline"]), "time limit does not end it") {
				t.Errorf("paused: %v %v", since["headline"], err)
			}
			_ = os.Remove(d.trial)
			if _, err := Stop(d.trial, "user"); err != nil {
				t.Fatal(err)
			}
			_ = sleeper.Wait()
			if s := d.snap(); util.Get(s, "process", "state") != "idle" || util.Get(s, "output", "dir") != out {
				t.Fatalf("after the stop: %v %v", s["process"], util.Get(s, "output", "dir"))
			} else if util.Get(s, "locks", "settings") != nil {
				t.Fatal("the page does not let the person repair the file")
			}
			if res, err := exportRun(d.trial, "user", "demo-r1", nil); err != nil || len(util.List(res["files"])) != 3 {
				t.Fatalf("export: %v %v", res, err)
			}
		})
	}
}

func TestARestartHereIsRefusedWhenTheFileNamesAnotherFolderNow(t *testing.T) {
	d := newDemo(t, "0")
	d.terminalRun(d.trial)
	d.set("trial", "output_dir", "elsewhere", 0)
	if err := restartPreflight(d.trial, d.spec(), "same-folder", d.plan()); err == nil ||
		!strings.Contains(err.Error(), "the run goes on: the trial file names another output folder") {
		t.Fatalf("here: %v", err)
	}
	if err := restartPreflight(d.trial, d.spec(), "fresh-folder", d.plan()); err != nil {
		t.Fatalf("fresh folder: %v", err)
	}
}

func TestAnotherTrialsRunIsNotTakenForThisOnes(t *testing.T) {
	d := newDemo(t, "0")
	_, sleeper := d.terminalRun(filepath.Join(filepath.Dir(d.trial), "b.toml"))
	d.write("[trial")
	if got := util.Get(d.snap(), "process", "state"); got != "idle" {
		t.Fatalf("state %v", got)
	}
	if _, err := Stop(d.trial, "user"); err == nil || err.Error() != "no run is in progress" {
		t.Fatalf("stop: %v", err)
	}
	if !alive(sleeper.Process.Pid) {
		t.Fatal("the other trial's run was stopped")
	}
	_ = os.Remove(d.trial)
	if _, err := Snapshot(d.trial, SnapshotOpts{}); err == nil || !strings.Contains(err.Error(), "trial file not found") {
		t.Fatalf("a missing trial file nobody runs: %v", err)
	}
}

// terminalRun is a stand-in for an `ajx run` of trial: its records in this
// trial's output folder, and a live process that looks like one.
func (d *demo) terminalRun(trial string) (string, *exec.Cmd) {
	d.t.Helper()
	sleeper := exec.Command("sleep", "60")
	sleeper.Args[0] = "ajx run x"
	if err := sleeper.Start(); err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() })
	until(d.t, 5*time.Second, func() bool { return isAjx(sleeper.Process.Pid, "run") == 1 })
	out := d.out()
	if err := os.MkdirAll(filepath.Join(out, "runs"), 0o755); err != nil {
		d.t.Fatal(err)
	}
	_ = writePrivate(filepath.Join(out, "matrix-plan.json"), M{"trial_file": trial, "order": []any{"demo-r1"}})
	dev, ino := util.FileID(out)
	_ = writePrivate(filepath.Join(out, ".lock"), M{"pid": sleeper.Process.Pid, "host": hostname(), "at": util.Now(),
		"place": M{"run_dir": out, "dev": dev, "ino": ino}})
	return out, sleeper
}

func TestEndsShowsHowTheTextEnds(t *testing.T) {
	const end = "NOT DONE: the deploy step failed"
	got := ends("Begin "+strings.Repeat("é ", 500)+end, 400)
	if !strings.HasPrefix(got, "Begin ") || !strings.HasSuffix(got, end) || !strings.Contains(got, " […] ") || util.RuneLen(got) != 400 {
		t.Fatalf("%q", got)
	}
}

func TestTheConsoleShowsHowTheWorkersTextEnds(t *testing.T) {
	const end = "NOT DONE: the deploy step failed"
	d := newDemo(t, "0")
	rd := filepath.Join(d.out(), "runs", "demo-r1")
	text := "Begin " + strings.Repeat("step ", 500) + end
	writeJSONFile(t, filepath.Join(rd, "telemetry.execute.json"), M{"events": []any{}, "final_text": text})
	writeJSONFile(t, filepath.Join(rd, "run.json"), M{"task_outcome_declared": text})
	writeJSONFile(t, filepath.Join(rd, "state.json"), M{"stages": M{"execute": M{"status": "done"}}, "execute": M{"exit_code": int64(1)}})
	snap, err := Snapshot(d.trial, SnapshotOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if said := util.S(util.Maps(snap["runs"])[0]["declared"]); !strings.HasSuffix(said, end) || util.RuneLen(said) != 400 {
		t.Errorf("declared: %q", said)
	}
	if why := util.S(util.Get(util.Maps(snap["runs"])[0], "result", "error")); !strings.HasSuffix(why, end) || util.RuneLen(why) != 300 {
		t.Errorf("error: %q", why)
	}
}
