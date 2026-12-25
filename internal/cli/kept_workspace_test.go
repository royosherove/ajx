package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A workspace that was asked for with --keep-workspace stays whole, whatever runs later, until an archive is named by
// itself. A cleanup that ajx prints names an archive too: that is no wish to put the workspace away.
func TestAKeptWorkspaceStays(t *testing.T) {
	const line = "stays as it is"
	for _, older := range []bool{false, true} { // it did not note the wish; here with an environment profile, too
		t.Run(fmt.Sprintf("older=%v", older), func(t *testing.T) {
			trial, out, record, _ := namedStagesTrial(t, older)
			project := filepath.Join(filepath.Dir(trial), "project")
			write := func(path, text string) {
				t.Helper()
				if os.MkdirAll(filepath.Dir(path), 0o755) != nil || os.WriteFile(path, []byte(text), 0o644) != nil {
					t.Fatal("cannot write " + path)
				}
			}
			write(filepath.Join(project, ".gitignore"), "*.log\n")
			text, _ := os.ReadFile(trial)
			write(trial, strings.Replace(string(text), "[task]\n", "[task]\nfixture_dir = \"project\"\n", 1))
			run(t, "run", trial, "--no-synthesis", "--keep-workspace", "--runs", "a-r1")
			state := filepath.Join(out, "runs", "a-r1", "state.json")
			saved := readJSONFile(t, state)
			if saved["workspace_kept"] != true {
				t.Fatalf("the wish is not noted: %v", saved["workspace_kept"])
			}
			workspace := saved["paths"].(map[string]any)["workspace"].(string)
			mine := []string{filepath.Join(workspace, "notes.log"), filepath.Join(workspace, ".git", "mine")}
			for _, path := range mine {
				write(path, "mine\n")
			}
			if older {
				delete(saved, "workspace_kept")
				data, _ := json.Marshal(saved)
				write(state, string(data))
			}
			os.Remove(record)
			for _, more := range [][]string{{}, {"--cells", "a"}, {"--stages", "render"}, {"--stages", "teardown,release,render,archive"},
				{"--stages", "teardown,release,archive"}, {"--stages", "release,archive"},
				{"--stages", "execute,archive"}, {"--stages", "render", "away"}, {}} { // refused; its disk is not mounted
				away := len(more) == 3
				if away {
					more = more[:2]
					if err := os.Rename(workspace, workspace+".away"); err != nil {
						t.Fatal(err)
					}
				}
				code, stdout, stderr := run(t, append([]string{"run", trial, "--no-synthesis", "--runs", "a-r1"}, more...)...)
				if away {
					if err := os.Rename(workspace+".away", workspace); err != nil {
						t.Fatal(err)
					}
				}
				if strings.Contains(stdout, workspace+" "+line) != (len(more) == 0 || strings.Contains(more[1], "release") || more[1] == "a") {
					t.Errorf("%v: the line is wrong\n%s%s", more, stdout, stderr)
				}
				for _, path := range mine {
					if data, _ := os.ReadFile(path); string(data) != "mine\n" {
						t.Fatalf("%v (exit %d) took %s\n%s%s", more, code, path, stdout, stderr)
					}
				}
			}
			if calls := modelCalls(t, record); len(calls) != 0 {
				t.Errorf("model calls: %v", calls)
			}
			run(t, "run", trial, "--no-synthesis", "--runs", "b-r1") // another attempt is put away as ever
			if stageStatus(t, out, "b-r1", "archive") != "done" || stageStatus(t, out, "a-r1", "archive") != nil {
				t.Error("the wish for one attempt is not that for another")
			}
			run(t, "run", trial, "--no-synthesis", "--runs", "a-r1", "--stages", "archive,render")
			if _, err := os.Stat(workspace); err == nil || stageStatus(t, out, "a-r1", "archive") != "done" {
				t.Error("an archive that is named by itself is not made")
			}
		})
	}
}

// The wish counts also when no stage is left to run, and not for an attempt that was only run in parts.
func TestAWishToKeepIsNotedLater(t *testing.T) {
	trial, out, _, _ := namedStagesTrial(t, false)
	for _, id := range []string{"a-r1", "b-r1"} {
		run(t, "run", trial, "--no-synthesis", "--runs", id, "--stages", "prepare,execute,verify,teardown,normalize,narrate,release,extract,measure,render")
	}
	run(t, "run", trial, "--no-synthesis", "--runs", "a-r1", "--keep-workspace")
	run(t, "run", trial, "--no-synthesis", "--runs", "a-r1,b-r1")
	if stageStatus(t, out, "a-r1", "archive") != nil || stageStatus(t, out, "b-r1", "archive") != "done" {
		t.Fatalf("archive: %v, %v", stageStatus(t, out, "a-r1", "archive"), stageStatus(t, out, "b-r1", "archive"))
	}
}

// A preparation that failed is made again in a new folder. The kept one stays, also when that fails too.
func TestAKeptWorkspaceOfAFailedPreparationStays(t *testing.T) {
	trial, out, _, block := namedStagesTrial(t, false)
	os.WriteFile(block, nil, 0o644)
	run(t, "run", trial, "--no-synthesis", "--runs", "a-r1", "--keep-workspace")
	workspace := readJSONFile(t, filepath.Join(out, "runs", "a-r1", "state.json"))["paths"].(map[string]any)["workspace"].(string)
	mine := filepath.Join(workspace, "mine")
	if err := os.WriteFile(mine, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, fails := range []bool{true, false} {
		if !fails {
			os.Remove(block)
		}
		_, stdout, stderr := run(t, "run", trial, "--no-synthesis", "--runs", "a-r1")
		if _, err := os.Stat(mine); err != nil || fails && !strings.Contains(stdout, "prepared again, in a new folder") {
			t.Fatalf("%v\n%s%s", err, stdout, stderr)
		}
	}
	if stageStatus(t, out, "a-r1", "render") != "done" || stageStatus(t, out, "a-r1", "archive") != nil {
		t.Fatal("the attempt did not go on, or the wish is lost")
	}
}

// An ordered archive that waits for the teardown does not end the wish; one that a kill cut is finished by a plain run.
func TestAnOrderedArchiveThatDidNotEnd(t *testing.T) {
	trial, out, _, block := namedStagesTrial(t, true)
	text, _ := os.ReadFile(trial)
	os.WriteFile(trial, []byte(strings.Replace(string(text), "[reporter]\n", "[[teardown]]\nrun = \"test ! -f "+block+".down\"\n[reporter]\n", 1)), 0o644)
	os.WriteFile(block+".down", nil, 0o644)
	run(t, "run", trial, "--no-synthesis", "--runs", "a-r1", "--keep-workspace")
	path := filepath.Join(out, "runs", "a-r1", "state.json")
	state := readJSONFile(t, path)
	delete(state, "workspace_kept") // as an older ajx leaves it
	data, _ := json.Marshal(state)
	os.WriteFile(path, data, 0o644)
	run(t, "run", trial, "--no-synthesis", "--runs", "a-r1", "--stages", "archive,render")
	os.Remove(block + ".down")
	run(t, "run", trial, "--no-synthesis", "--runs", "a-r1", "--stages", "teardown,release,render,archive")
	state = readJSONFile(t, path)
	workspace := state["paths"].(map[string]any)["workspace"].(string)
	if _, err := os.Stat(workspace); err != nil || state["workspace_kept"] != true {
		t.Fatalf("the owed cleanup took the workspace: %v", err)
	}
	cut := map[string]any{"status": "running", "at": "2026-01-01T00:00:00Z"}
	again := func(more ...string) int {
		state = readJSONFile(t, path)
		state["stages"].(map[string]any)["archive"] = cut
		data, _ := json.Marshal(state)
		os.WriteFile(path, data, 0o644)
		code, _, _ := run(t, append([]string{"run", trial, "--no-synthesis", "--runs", "a-r1"}, more...)...)
		return code
	}
	if code, stdout, _ := run(t, "run", trial, "--no-synthesis", "--runs", "a-r1"); code != 0 {
		t.Fatalf("the refused archive still counts as a failure: %d\n%s", code, stdout)
	}
	if code := again("--keep-workspace"); code != 0 || stageStatus(t, out, "a-r1", "archive") != nil {
		t.Fatalf("a wish after a cut archive: exit %d, archive %v", code, stageStatus(t, out, "a-r1", "archive"))
	}
	again()
	if stageStatus(t, out, "a-r1", "archive") != "done" {
		t.Fatalf("archive: %v", stageStatus(t, out, "a-r1", "archive"))
	}
}
