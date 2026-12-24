package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// oneAttemptTrial is a finished trial of two cells with three attempts each.
// The worker and the reporter are the recording claude stand-in, so every
// model call the CLI would make is one line in the returned record file.
func oneAttemptTrial(t *testing.T, parallel int) (trial, out, record, marker string) {
	t.Helper()
	home := offline(t)
	fake := filepath.Join(home, "fake")
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "skills", "ajx", "tests", "fixtures", "recording-claude"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, "claude"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	record = filepath.Join(home, "calls.log")
	t.Setenv("AJX_FAKE_REC", record)
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	tmp := t.TempDir()
	marker = filepath.Join(tmp, "teardown.log")
	trial = filepath.Join(tmp, "trial.toml")
	os.WriteFile(filepath.Join(tmp, "task-prompt.md"), []byte("say hi\n"), 0o644)
	os.WriteFile(trial, []byte(fmt.Sprintf(`[trial]
id = "t"
product = "p"
workspace_root = %q
repetitions = 3
parallel = %d
timeout_seconds = 60
narrate_timeout_seconds = 60
[task]
prompt_file = "task-prompt.md"
[[verify]]
name = "true"
type = "shell"
run = "true"
[[teardown]]
run = "echo $AJX_RUN_TOKEN >> %s"
[reporter]
harness = "claude-code"
[[cells]]
id = "a"
harness = "claude-code"
[[cells]]
id = "b"
harness = "claude-code"
`, filepath.Join(tmp, "ws"), parallel, marker)), 0o644)
	if code, stdout, stderr := run(t, "run", trial); code != 0 {
		t.Fatalf("the full run: %d\n%s\n%s", code, stdout, stderr)
	}
	return trial, filepath.Join(tmp, "ajx-reports", "p", "t"), record, marker
}

// attemptFiles maps each attempt to a digest of every file under its folder.
func attemptFiles(t *testing.T, out string) map[string]string {
	t.Helper()
	sums := map[string]string{}
	entries, err := os.ReadDir(filepath.Join(out, "runs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		h := sha256.New()
		root := filepath.Join(out, "runs", e.Name())
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			rel, _ := filepath.Rel(root, p)
			fmt.Fprintf(h, "%s\x00%x\n", rel, sha256.Sum256(data))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		sums[e.Name()] = fmt.Sprintf("%x", h.Sum(nil))
	}
	return sums
}

// modelCalls lists the stand-in's calls as "<kind> <folder>", sorted; the
// folder is the last two parts of where the call ran (runs/a-r1/extract.reporter
// reads "a-r1/extract.reporter"). A version probe is not a model call.
func modelCalls(t *testing.T, record string) []string {
	t.Helper()
	data, _ := os.ReadFile(record)
	calls := []string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		kind, dir, _ := strings.Cut(line, "\t")
		if line == "" || kind == "version" {
			continue
		}
		calls = append(calls, kind+" "+filepath.Base(filepath.Dir(dir))+"/"+filepath.Base(dir))
	}
	sort.Strings(calls)
	return calls
}

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func lineCount(path string) int {
	data, _ := os.ReadFile(path)
	return strings.Count(string(data), "\n")
}

func changedAttempts(before, after map[string]string) []string {
	changed := []string{}
	for id, sum := range after {
		if before[id] != sum {
			changed = append(changed, id)
		}
	}
	sort.Strings(changed)
	return changed
}

// `ajx run --runs a-r2` acts on that attempt only: one analysis call for it,
// no second synthesis call while the asks stay the same, one teardown, and every other attempt's
// files stay byte for byte the same.
func TestRunOneAttemptLeavesTheOtherAttemptsAlone(t *testing.T) {
	for _, parallel := range []int{1, 2} {
		t.Run(fmt.Sprintf("parallel=%d", parallel), func(t *testing.T) {
			trial, out, record, marker := oneAttemptTrial(t, parallel)
			before := attemptFiles(t, out)
			if len(before) != 6 || lineCount(marker) != 6 {
				t.Fatalf("the full run made %d attempts and %d teardowns, want 6 and 6", len(before), lineCount(marker))
			}
			order := readJSONFile(t, filepath.Join(out, "matrix-plan.json"))["order"]

			os.Remove(record)
			if code, stdout, stderr := run(t, "run", trial, "--runs", "a-r2", "--stages", "extract,measure,render"); code != 0 {
				t.Fatalf("analysis of one attempt: %d\n%s\n%s", code, stdout, stderr)
			}
			// the asks came out the same, so the kept synthesis is used and not paid for again
			want := []string{"report-schema a-r2/extract.reporter"}
			if got := modelCalls(t, record); !reflect.DeepEqual(got, want) {
				t.Fatalf("model calls %v, want %v", got, want)
			}
			after := attemptFiles(t, out)
			if got := changedAttempts(before, after); !reflect.DeepEqual(got, []string{"a-r2"}) {
				t.Fatalf("attempts with changed files %v, want only a-r2", got)
			}
			if got := readJSONFile(t, filepath.Join(out, "matrix-plan.json"))["order"]; !reflect.DeepEqual(got, order) {
				t.Fatalf("the recorded order changed to %v", got)
			}

			os.Remove(record)
			code, _, said := run(t, "run", trial, "--runs", "a-r2", "--stages", "teardown,render")
			_, back, _ := strings.Cut(said, "command:\n")
			back, _, _ = strings.Cut(back, "\n")
			if out, err := exec.Command("/bin/sh", "-c", back).CombinedOutput(); code != 2 || back == "" || err != nil {
				t.Fatalf("%d, the way out %q: %v %s", code, back, err, out)
			}
			if code, stdout, stderr := run(t, "run", trial, "--runs", "a-r2", "--stages", "teardown,render"); code != 0 {
				t.Fatalf("cleanup of one attempt: %d\n%s\n%s", code, stdout, stderr)
			}
			if lineCount(marker) != 7 {
				t.Fatalf("teardown ran %d more time(s), want 1", lineCount(marker)-6)
			}
			if got := modelCalls(t, record); len(got) != 0 {
				t.Fatalf("cleanup made model calls: %v", got)
			}
			if got := changedAttempts(after, attemptFiles(t, out)); !reflect.DeepEqual(got, []string{"a-r2"}) {
				t.Fatalf("attempts with changed files after cleanup %v, want only a-r2", got)
			}
		})
	}
}

// An attempt that is not in the plan refuses the whole request: nothing runs,
// no model is called, no file changes.
func TestRunRefusesAnAttemptThatIsNotInThePlan(t *testing.T) {
	trial, out, record, marker := oneAttemptTrial(t, 1)
	before := attemptFiles(t, out)
	os.Remove(record)
	all := "['a-r1', 'b-r1', 'a-r2', 'b-r2', 'b-r3', 'a-r3']"
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--runs", "a-r9"}, "unknown attempt id(s) ['a-r9']; attempts are " + all},
		{[]string{"--runs", "a-r1,zz-r1"}, "unknown attempt id(s) ['zz-r1']; attempts are " + all},
		{[]string{"--runs", "a"}, "unknown attempt id(s) ['a']; attempts are " + all},
		{[]string{"--runs", ""}, "no attempt id was given; attempts are " + all},
		{[]string{"--runs="}, "no attempt id was given; attempts are " + all},
		{[]string{"--cells", "b", "--runs", "a-r1"}, "unknown attempt id(s) ['a-r1']; attempts are ['b-r1', 'b-r2', 'b-r3']"},
	} {
		for _, stages := range []string{"extract,measure,render", "teardown,render"} {
			code, _, stderr := run(t, append(append([]string{"run", trial}, c.args...), "--stages", stages)...)
			if code != 2 || strings.TrimSpace(stderr) != "trial file error: "+c.want {
				t.Errorf("%v %s: exit %d, %q", c.args, stages, code, stderr)
			}
		}
	}
	if got := modelCalls(t, record); len(got) != 0 || lineCount(marker) != 6 {
		t.Fatalf("a refused request ran something: calls %v, teardowns %d", got, lineCount(marker))
	}
	if got := changedAttempts(before, attemptFiles(t, out)); len(got) != 0 {
		t.Fatalf("a refused request changed %v", got)
	}
}
