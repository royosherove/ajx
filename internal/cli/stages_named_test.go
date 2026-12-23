package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// namedStagesTrial is a trial that has not run: cells a, b and c, one attempt
// each, with the recording claude stand-in. Its preflight fails while the file
// block exists. profile puts the cells in a local environment profile.
func namedStagesTrial(t *testing.T, profile bool) (trial, out, record, block string) {
	t.Helper()
	home := offline(t)
	fake := filepath.Join(home, "fake")
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "skills", "ajx", "tests", "fixtures", "recording-claude"))
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(fake, 0o755)
	if err := os.WriteFile(filepath.Join(fake, "claude"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	record = filepath.Join(home, "calls.log")
	t.Setenv("AJX_FAKE_REC", record)
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	tmp := t.TempDir()
	trial, block = filepath.Join(tmp, "trial.toml"), filepath.Join(tmp, "block")
	os.WriteFile(filepath.Join(tmp, "task-prompt.md"), []byte("say hi\n"), 0o644)
	text := fmt.Sprintf(`[trial]
id = "t"
product = "p"
workspace_root = %q
output_dir = %q
timeout_seconds = 60
narrate_timeout_seconds = 60
[task]
prompt_file = "task-prompt.md"
[[preflight]]
name = "service"
run = "test ! -f %s"
[[verify]]
name = "true"
run = "true"
[reporter]
harness = "claude-code"
`, filepath.Join(tmp, "ws"), filepath.Join(tmp, "out"), block)
	in := ""
	if profile {
		text += fmt.Sprintf("[auth.key]\ntype = \"env\"\nisolates_config = true\nenv = { ANTHROPIC_API_KEY = \"stand-in\" }\n"+
			"[environments.dev]\nbackend = \"local\"\n[env]\nPATH = %q\nAJX_FAKE_REC = %q\n", os.Getenv("PATH"), record)
		in = "environment = \"dev\"\nauth = \"key\"\n"
	}
	for _, id := range []string{"a", "b", "c"} {
		text += "[[cells]]\nid = \"" + id + "\"\nharness = \"claude-code\"\n" + in
	}
	os.WriteFile(trial, []byte(text), 0o644)
	return trial, filepath.Join(tmp, "out"), record, block
}

func stageStatus(t *testing.T, out, id, stage string) any {
	t.Helper()
	marks, _ := readJSONFile(t, filepath.Join(out, "runs", id, "state.json"))["stages"].(map[string]any)
	mark, _ := marks[stage].(map[string]any)
	return mark["status"]
}

// `--stages X` starts X and nothing else. A stage that is refused (narrate
// after the archive or the release) leaves the list; the empty list that is
// left means nothing, not every stage. a and b are finished, c failed its
// preflight: c's worker must never start.
func TestNamedStagesStartOnlyWhatTheyName(t *testing.T) {
	for _, profile := range []bool{false, true} {
		t.Run(fmt.Sprintf("released=%v", profile), func(t *testing.T) {
			trial, out, record, block := namedStagesTrial(t, profile)
			first := []string{"run", trial, "--no-synthesis"}
			if profile { // released and not archived
				first = append(first, "--keep-workspace")
			}
			run(t, append(first, "--runs", "a-r1,b-r1")...)
			os.WriteFile(block, nil, 0o644)
			run(t, append(first, "--runs", "c-r1")...)
			os.Remove(block)
			if stageStatus(t, out, "a-r1", "extract") != "done" || stageStatus(t, out, "c-r1", "prepare") != "error" {
				t.Fatal("the attempts are not as this test needs them")
			}
			kept, _ := filepath.Glob(filepath.Join(filepath.Dir(trial), "ws", "*"))
			if profile != (len(kept) > 0) {
				t.Fatalf("workspaces %v", kept)
			}
			for _, stages := range []string{"narrate", "verify", "teardown", "normalize", "release", "measure", "render", "prepare",
				"execute", "narrate,render", "measure,render", "teardown,render", "extract", "narrate,extract", "extract,measure,render"} {
				os.Remove(record)
				os.RemoveAll(filepath.Join(out, "synthesis")) // nothing to reuse: a call would be made
				_, stdout, stderr := run(t, "run", trial, "--stages", stages)
				want := []string{}
				if strings.Contains(stages, "extract") {
					want = []string{"report-schema a-r1/extract.reporter", "report-schema b-r1/extract.reporter", "report-schema synthesis/synthesize.reporter"}
				}
				if got := modelCalls(t, record); !reflect.DeepEqual(got, want) {
					t.Errorf("--stages %s started %v, want %v\n%s%s", stages, got, want, stdout, stderr)
				}
			}
			if left, _ := filepath.Glob(filepath.Join(filepath.Dir(trial), "ws", "*")); !reflect.DeepEqual(left, kept) {
				t.Errorf("a stage request moved a kept workspace: %v, was %v", left, kept)
			}
		})
	}
}

// Without an archive or a release narrate can be told again: that, and only that.
func TestNarrateAgainInAKeptWorkspace(t *testing.T) {
	trial, out, record, _ := namedStagesTrial(t, false)
	if code, stdout, stderr := run(t, "run", trial, "--runs", "a-r1", "--keep-workspace"); code != 0 {
		t.Fatalf("%d %s %s", code, stdout, stderr)
	}
	os.Remove(record)
	run(t, "run", trial, "--runs", "a-r1", "--stages", "narrate")
	calls := modelCalls(t, record)
	// the stand-in's own words are too short, so the stage asks the reporter as well
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "narrate ") || calls[1] != "report a-r1/reconstruct.reporter" || stageStatus(t, out, "a-r1", "archive") != nil {
		t.Fatalf("calls %v, archive %v", calls, stageStatus(t, out, "a-r1", "archive"))
	}
	// asked to keep the workspace, archive is not redone, and its mark is not lost
	run(t, "run", trial, "--runs", "a-r1", "--stages", "archive")
	run(t, "run", trial, "--runs", "a-r1", "--stages", "archive", "--keep-workspace")
	if stageStatus(t, out, "a-r1", "archive") != "done" {
		t.Fatal("the archive mark is lost")
	}
}

// advised is the command that text names, as the arguments a person would type.
func advised(t *testing.T, trial, text string) []string {
	t.Helper()
	found := regexp.MustCompile("ajx run <trial>( [^`)\n]*)").FindAllStringSubmatch(text, -1)
	if len(found) != 1 {
		t.Fatalf("want one command in:\n%s", text)
	}
	return append([]string{"run", trial}, strings.Fields(found[0][1])...)
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// An extraction that failed is not ok. The command in its asks.md repairs that
// attempt and no other, and one that fails again overwrites no good asks.
func TestTheAdviceAfterAFailedExtractionRepairsThatAttempt(t *testing.T) {
	trial, out, record, _ := namedStagesTrial(t, false)
	t.Setenv("AJX_FAKE_FAIL", "extract")
	if code, stdout, _ := run(t, "run", trial, "--runs", "a-r1"); code != 1 || stageStatus(t, out, "a-r1", "extract") != "error" {
		t.Fatalf("a failed extraction: exit %d\n%s", code, stdout)
	}
	t.Setenv("AJX_FAKE_FAIL", "")
	run(t, "run", trial, "--runs", "b-r1,c-r1")
	asks, advice := filepath.Join(out, "runs", "a-r1", "asks.md"), []string(nil)
	advice = advised(t, trial, readText(t, asks))
	before := attemptFiles(t, out)

	os.Remove(record)
	if code, stdout, stderr := run(t, advice...); code != 0 {
		t.Fatalf("%v: %d %s %s", advice, code, stdout, stderr)
	}
	want := []string{"report-schema a-r1/extract.reporter", "report-schema synthesis/synthesize.reporter"}
	if got := modelCalls(t, record); !reflect.DeepEqual(got, want) {
		t.Errorf("%v started %v, want %v", advice, got, want)
	}
	after := attemptFiles(t, out)
	if got := changedAttempts(before, after); !reflect.DeepEqual(got, []string{"a-r1"}) {
		t.Errorf("%v changed %v", advice, got)
	}
	if text := readText(t, asks); !strings.Contains(text, "Fake ask") || strings.Contains(text, "ajx run") {
		t.Errorf("asks.md after the repair:\n%s", text)
	}

	// every attempt again, and every call fails: all good asks stay, and it is said
	t.Setenv("AJX_FAKE_FAIL", "extract")
	os.Remove(record)
	code, _, _ := run(t, "run", trial, "--stages", "extract,measure,render")
	if calls := modelCalls(t, record); code != 1 || len(calls) != 3 {
		t.Errorf("exit %d, calls %v; the kept synthesis still fits the kept asks", code, calls)
	}
	for _, id := range []string{"a-r1", "b-r1", "c-r1"} {
		text := readText(t, filepath.Join(out, "runs", id, "asks.md"))
		if !strings.Contains(text, "Fake ask") || !strings.Contains(text, "The last extraction did not end well") ||
			!strings.Contains(readText(t, filepath.Join(out, "runs", id, "report.html")), "those of an earlier extraction") ||
			!slices.Contains(advised(t, trial, text), id) || stageStatus(t, out, id, "extract") != "error" {
			t.Errorf("%s after a failed repair:\n%s", id, text)
		}
	}
	// a plain rerun repairs it too, and the page says so
	t.Setenv("AJX_FAKE_FAIL", "")
	if code, stdout, stderr := run(t, "run", trial); code != 0 || strings.Contains(readText(t, asks), "did not end well") {
		t.Errorf("plain rerun: %d %s %s\n%s", code, stdout, stderr, readText(t, asks))
	}
}

// When the journey failed as well, the named command tells it again and extracts the asks.
func TestTheAdviceAfterAFailedJourneyRepairsThatAttempt(t *testing.T) {
	trial, out, record, _ := namedStagesTrial(t, false)
	t.Setenv("AJX_FAKE_FAIL", "narrate,report")
	run(t, "run", trial, "--runs", "a-r1")
	t.Setenv("AJX_FAKE_FAIL", "")
	run(t, "run", trial, "--runs", "b-r1")
	advice := advised(t, trial, readText(t, filepath.Join(out, "runs", "a-r1", "asks.md")))
	os.Remove(record)
	if code, stdout, stderr := run(t, advice...); code != 0 {
		t.Errorf("%v: %d %s %s", advice, code, stdout, stderr)
	}
	calls := strings.Join(modelCalls(t, record), "\n")
	if strings.Contains(calls, "execute") || strings.Contains(calls, "b-r1") || !strings.Contains(calls, "a-r1/extract.reporter") ||
		!strings.Contains(readText(t, filepath.Join(out, "runs", "a-r1", "asks.md")), "Fake ask") {
		t.Errorf("%v started\n%s", advice, calls)
	}
}

// The advice of an export works as typed: for a lost file, and for a report that was never finished.
func TestTheAdviceOfAnExportWorks(t *testing.T) {
	trial, out, record, _ := namedStagesTrial(t, false)
	run(t, "run", trial, "--runs", "a-r1")
	run(t, "run", trial, "--runs", "b-r1", "--stages", "prepare,execute")
	for _, c := range []struct {
		id, lost string
		calls    int
	}{{"a-r1", "asks.md", 0}, {"a-r1", "asks.json", 1}, {"b-r1", "", 4}} { // 4: narrate, report, extract, synthesis
		args := []string{"export", trial, "--run", c.id, "--dest", filepath.Join(t.TempDir(), "x")}
		if c.lost != "" {
			os.Remove(filepath.Join(out, "runs", c.id, c.lost))
		}
		if c.lost == "asks.json" {
			args = append(args, "--ask", "ASK-001", "--format", "issue")
		}
		code, stdout, stderr := run(t, args...)
		if code == 0 {
			t.Fatalf("%s without %s was exported", c.id, c.lost)
		}
		advice := advised(t, trial, stdout+stderr)
		os.Remove(record)
		run(t, advice...)
		if calls := modelCalls(t, record); len(calls) != c.calls {
			t.Errorf("%v started %v, want %d", advice, calls, c.calls)
		}
		if code, stdout, stderr := run(t, args...); code != 0 {
			t.Errorf("%v did not repair %s of %s: %s%s", advice, c.lost, c.id, stdout, stderr)
		}
	}
	os.WriteFile(filepath.Join(filepath.Dir(trial), "block"), nil, 0o644)
	run(t, "run", trial, "--runs", "c-r1")
	if _, stdout, stderr := run(t, "export", trial, "--run", "c-r1"); strings.Contains(stdout+stderr, "ajx run") ||
		!strings.Contains(stdout+stderr, "its task has not run to an end") {
		t.Errorf("advice for an attempt whose task never ran: %s%s", stdout, stderr)
	}
}

// A script's unset variable names nothing: refused, never the whole trial or a run without its policy.
func TestAnEmptySelectorIsRefused(t *testing.T) {
	trial, out, record, _ := namedStagesTrial(t, false)
	for _, args := range [][]string{{"run", "--cells", ""}, {"run", "--cells="}, {"run", "--stages", ""}, {"run", "--stages=", "--cells", "a"},
		{"run", "--dry-run", "--cells", ""}, {"ci", "--cells", ""}, {"ci", "--policy", ""}, {"ci", "--policy="}, {"ci", "--min-success-rate", ""}} {
		code, stdout, stderr := run(t, append([]string{args[0], trial}, args[1:]...)...)
		if code != 2 || !strings.Contains(stderr, "leave the option out") {
			t.Errorf("%q: exit %d %s%s", args, code, stdout, stderr)
		}
	}
	if calls := modelCalls(t, record); len(calls) != 0 || isDir(out) {
		t.Fatalf("a refused request started %v, output folder %v", calls, isDir(out))
	}
}

// The version of an agent is asked with the command as it is written, outside
// the task's workspace. Its program is not the worker's here, so the worker's
// program starts once: for the task.
func TestAVersionCommandNeverStartsTheWorker(t *testing.T) {
	trial, out, _, _ := namedStagesTrial(t, true)
	tmp := filepath.Dir(trial)
	bin := filepath.Join(tmp, "bin")
	os.Mkdir(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "run-agent"), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> "+filepath.Join(tmp, "worker.log")+"\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "my-agent"), []byte("#!/bin/sh\npwd >> "+filepath.Join(tmp, "version.log")+"\necho my-agent 1.0 $1\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	text := readText(t, trial)
	text = strings.Replace(text, "[auth.key]", "[adapters.mine]\nexecute = [\"run-agent\", \"{prompt}\"]\nversion = [\"my-agent\", \"--version\"]\n[auth.key]", 1)
	text = strings.Replace(text, "PATH = \"", "PATH = \""+bin+":", 1)
	text = strings.Replace(text, "id = \"a\"\nharness = \"claude-code\"", "id = \"a\"\nharness = \"mine\"", 1)
	os.WriteFile(trial, []byte(text), 0o644)
	_, stdout, stderr := run(t, "run", trial, "--runs", "a-r1", "--no-synthesis")
	if got := readText(t, filepath.Join(tmp, "worker.log")); got != "say hi\n\n" && got != "say hi\n" {
		t.Fatalf("the worker's program was started with %q\n%s%s", got, stdout, stderr)
	}
	env := readJSONFile(t, filepath.Join(out, "runs", "a-r1", "environment.json"))
	harness, _ := env["harness"].(map[string]any)
	if harness["version_before"] != "my-agent 1.0 --version" || env["harness_version_after"] != "my-agent 1.0 --version" {
		t.Errorf("recorded versions: %v and %v", harness["version_before"], env["harness_version_after"])
	}
	for _, where := range strings.Fields(readText(t, filepath.Join(tmp, "version.log"))) {
		if strings.Contains(where, string(filepath.Separator)+"ws"+string(filepath.Separator)) {
			t.Errorf("the version command ran in the workspace %s", where)
		}
	}
}

// The worker's own account is replaced only by a new own account: a second try
// that fails keeps it, says so, and starts no reporter call.
func TestTheWorkersOwnAccountIsNotReplacedByAReconstruction(t *testing.T) {
	trial, out, record, _ := namedStagesTrial(t, false)
	long := `\n# Journey\n` + strings.Repeat(" The port was not in the docs, so I looked it up.", 12)
	t.Setenv("AJX_FAKE_TOLD", long)
	run(t, "run", trial, "--runs", "a-r1", "--keep-workspace")
	journey := filepath.Join(out, "runs", "a-r1", "journey.md")
	own, page := readText(t, journey), filepath.Join(out, "runs", "a-r1", "report.html")
	if !strings.Contains(own, "provenance: self-narrated") {
		t.Fatalf("not the worker's own account:\n%s", own)
	}
	os.Remove(record)
	t.Setenv("AJX_FAKE_TOLD", "")
	t.Setenv("AJX_FAKE_FAIL", "narrate")
	code, stdout, _ := run(t, "run", trial, "--runs", "a-r1", "--stages", "narrate,render")
	if calls := modelCalls(t, record); code != 1 || len(calls) != 1 || !strings.HasPrefix(calls[0], "narrate ") {
		t.Errorf("exit %d, started %v", code, calls)
	}
	if readText(t, journey) != own || !strings.Contains(stdout, "the journey of before is kept") ||
		!strings.Contains(readText(t, page), "The journey shown is the one of before") {
		t.Errorf("the own account is gone, or it is not said:\n%s\n%s", stdout, readText(t, journey))
	}
	// after the archive the session is gone: a plain rerun keeps it, for no money, and all is well again
	run(t, "run", trial, "--runs", "a-r1", "--stages", "archive")
	os.Remove(record)
	code, stdout, stderr := run(t, "run", trial, "--runs", "a-r1")
	if calls := modelCalls(t, record); code != 0 || len(calls) != 0 || readText(t, journey) != own || strings.Contains(readText(t, page), "of before") {
		t.Errorf("plain rerun: exit %d, started %v\n%s%s", code, calls, stdout, stderr)
	}
}

// A folder of an older ajx, which called a failed extraction done, is repaired by a plain rerun.
func TestAnOldFailedExtractionIsRepairedByAPlainRerun(t *testing.T) {
	trial, out, record, _ := namedStagesTrial(t, false)
	run(t, "run", trial, "--runs", "a-r1")
	for _, status := range []string{"failed: reporter returned no valid register (error)", "skipped: no journey to extract from"} {
		os.WriteFile(filepath.Join(out, "runs", "a-r1", "asks.json"), []byte(`{"asks": [], "extraction_status": "`+status+`"}`), 0o644)
		os.Remove(record)
		code, _, _ := run(t, "run", trial, "--runs", "a-r1")
		if calls := modelCalls(t, record); code != 0 || !reflect.DeepEqual(calls, []string{"report-schema a-r1/extract.reporter"}) ||
			!strings.Contains(readText(t, filepath.Join(out, "runs", "a-r1", "asks.md")), "Fake ask") {
			t.Errorf("%s: exit %d, calls %v", status, code, calls)
		}
	}
}
