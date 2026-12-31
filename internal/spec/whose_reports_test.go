package spec

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// Reports of ajx are known by what is in the folder. Python: test_whose_reports.py.
func TestWhoseReports(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/whose_reports.json")
	if err != nil {
		t.Fatal(err)
	}
	top := Resolve(t.TempDir())
	repo := top + "/repo"
	var scene struct {
		Files, Elsewhere map[string]string
		Untracked, Named []string
		Left             map[string]bool `json:"left_out"`
		Old              string
	}
	if err := json.Unmarshal([]byte(strings.NewReplacer("$REPO", repo, "$OLD", top+"/before", "$ELSE", top+"/else").Replace(string(data))), &scene); err != nil {
		t.Fatal(err)
	}
	laidOut(t, repo, scene.Files)
	laidOut(t, repo, map[string]string{"trials/x/trial.toml": ""})
	laidOut(t, top+"/else", scene.Elsewhere)
	for name, to := range map[string]string{"to-old": top + "/else", "to-own": top + "/own"} {
		if err := os.Symlink(to, repo+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-f", "."}, append([]string{"rm", "-q", "--cached", "-r"}, scene.Untracked...)} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %s", args, out)
		}
	}
	sp := M{"path": repo + "/trials/x/trial.toml", "task": M{"fixture_dir": repo}, "trial": M{"output_dir": repo + "/trials/x/ajx-reports/p/x", "workspace_root": top + "/ws"}}
	leaveOut := FixtureLeavesOut(sp)
	for _, name := range util.SortedKeys(scene.Left) { // a folder before what is in it, as a copy goes
		if got, want := leaveOut(repo+"/"+name), scene.Left[name]; got != want {
			t.Errorf("%s: left out %v, want %v", name, got, want)
		}
	}
	notes := LeftOutNotes(sp)
	if len(notes) != 2 || !strings.Contains(notes[0], " Not in it: "+InputList(scene.Named)+". ") || !strings.Contains(notes[0], onlyTracked) || !strings.Contains(notes[1], "can read them: "+scene.Old+". ") {
		t.Errorf("%q", notes)
	}
	look, err := LookAtProject(sp, false)
	if err != nil || look.marks["example/verify.json"] == "" || look.marks["cleaned/own.txt"] == "" || look.marks["old-runs/a-r1/state.json"] == "" {
		t.Error("the loss of these would not be told", err)
	}

	laidOut(t, repo, map[string]string{"chosen/runs/a-r1/state.json": `{"stages": {"archive": {}}}`})
	// The task is about these reports: the trial lies elsewhere and names the folder itself.
	if FixtureLeavesOut(M{"path": top + "/t/trial.toml", "task": M{"fixture_dir": repo + "/chosen"}, "trial": sp["trial"]})(repo + "/chosen/runs/a-r1") {
		t.Error("the person's choice was left out")
	}
}

// An older ajx took the reports of another trial for starting files. That they are left out now, or the person's folder is not, is no change of theirs.
func TestAnUpdateOfAjxChangesNoStartingFiles(t *testing.T) {
	top := Resolve(t.TempDir())
	repo, out := top+"/repo", top+"/out"
	laidOut(t, repo, map[string]string{"a.txt": "a", "old/runs/a-r1/state.json": `{"stages": {"archive": {}}}`, "old/runs/exp/own.csv": "own", "old/runs/a-r1/x": "x", "b/matrix-plan.json": `{"trial_file": "` + repo + `/t.toml"}`, "b/runs/exp-r1/run.json": "{}"})
	for _, args := range []string{"init -q", "add -f old/runs/exp b/runs/exp-r1"} {
		if said, err := exec.Command("git", append([]string{"-C", repo}, strings.Fields(args)...)...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %s", args, said)
		}
	}
	laidOut(t, top, map[string]string{"t/trial.toml": "", "out/runs/a-r1/state.json": "{}"})
	sp := M{"path": top + "/t/trial.toml", "task": M{"fixture_dir": repo}, "trial": M{"output_dir": out, "workspace_root": top + "/ws"}, "cells": []any{}}
	record := func(at time.Time, more string) []string {
		laidOut(t, out, map[string]string{InputsFile: `{"recorded_at": "` + at.UTC().Format("2006-01-02T15:04:05.000Z") + `", ` + more + `"ajx_files": [], "files": {"trial": {}, "fixture": {"a.txt": "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb 1", "old/runs/a-r1/state.json": "x", "old/runs/exp/other": "x", "old/runs/a-r1/x": "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881 1"}}}`})
		return CheckInputs(sp).Changed
	}
	if got := record(time.Now().Add(time.Minute), ""); len(got) != 2 || !strings.Contains(got[0], "old/runs/exp/other (gone") || !strings.Contains(got[1], "old/runs/exp/own.csv (new") {
		t.Errorf("the reports and exp-r1 are no change, the person's own files are: %q", got)
	}
	if got := record(time.Now().Add(-time.Hour), ""); !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "own.csv (new") }) {
		t.Errorf("a file that came later is new: %q", got)
	}
	if got := record(time.Now().Add(time.Minute), `"reports_by": "content", `); len(got) != 4 {
		t.Errorf("with a record of this ajx each change counts: %q", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "old/runs/a-r1/state.json")); err != nil {
		t.Error(err)
	}
}

// The folder of a file of the person becomes the output folder of another trial after the first attempt: the file is no less there, and the next
// attempt gets it too. What another trial's ajx wrote at that moment was never a starting file.
func TestAFileThatIsThereIsNotGone(t *testing.T) {
	top := Resolve(t.TempDir())
	repo := top + "/repo"
	mark := func(text string) string { return fmt.Sprintf("%x %d", sha256.Sum256([]byte(text)), len(text)) }
	plan := `{"task_prompt_sha256": "x", "trial_file": "` + repo + `/two/trial.toml", "output_dir": "` + repo + `/%s"}`
	laidOut(t, repo, map[string]string{"one/trial.toml": "", "one/out/runs/a-r1/state.json": "{}", "one/out/runs/a-r1/verify.json": `{"window": {"start": "2026-12-28T00:00:00.500Z", "end": "2026-12-28T00:00:00.600Z"}}`, "reports/q3.md": "q", "reports/matrix-plan.json": fmt.Sprintf(plan, "reports"),
		"two/out/.gitignore": util.IgnoreAll, "gate/ci-summary.md": "## AJX: ours", "gate/matrix-plan.json": fmt.Sprintf(plan, "gate"), "two/out/matrix-plan.json": fmt.Sprintf(plan, "two/out"), "one/data/d.csv": "d", "one/data/matrix-plan.json": fmt.Sprintf(plan, "one/data")})
	for _, args := range []string{"init -q", "add -f gate/ci-summary.md"} {
		if said, err := exec.Command("git", append([]string{"-C", repo}, strings.Fields(args)...)...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %s", args, said)
		}
	}
	for _, fixture := range []string{repo, repo + "/reports", ""} {
		sp := M{"path": repo + "/one/trial.toml", "task": M{"fixture_dir": fixture}, "trial": M{"output_dir": repo + "/one/out", "workspace_root": top + "/ws"}, "cells": []any{}}
		all := map[string]M{"trial": {"data/d.csv": mark("d")}}
		if fixture == repo {
			all["fixture"] = M{"reports/q3.md": mark("q"), "gate/ci-summary.md": mark("## AJX: ours"), "two/out/.gitignore": mark(util.IgnoreAll), "two/before/.gitignore": mark(util.IgnoreAll)}
		} else if fixture != "" {
			all["fixture"] = M{"q3.md": mark("q")}
		}
		if err := util.WriteJSON(repo+"/one/out/"+InputsFile, M{"recorded_at": "2026-12-28T00:00:00.000Z", "ended_at": "2026-12-28T00:00:01.000Z", "reports_by": byContent, "ajx_files": []any{}, "files": all}); err != nil {
			t.Fatal(err)
		}
		changed := func() string { return strings.Join(CheckInputs(sp).Changed, ", ") }
		if c := CheckInputs(sp); len(c.Changed)+len(c.Unsure) > 0 || fixture != "" && len(c.StartedFrom(sp)) > 0 {
			t.Errorf("%s: %q %q %v", fixture, c.Changed, c.Unsure, c.StartedFrom(sp))
		}
		laidOut(t, repo, map[string]string{"reports/q3.md": "other", "one/data/d.csv": "other"})
		if got := changed(); !strings.Contains(got, "data/d.csv (changed") || fixture != "" && !strings.Contains(got, "q3.md (changed") {
			t.Errorf("%s: a real change is not told: %s", fixture, got)
		}
		for _, name := range []string{"reports/q3.md", "one/data/d.csv"} {
			if err := os.Remove(repo + "/" + name); err != nil {
				t.Fatal(err)
			}
		}
		if got := changed(); !strings.Contains(got, "data/d.csv (gone") || fixture != "" && !strings.Contains(got, "q3.md (gone") {
			t.Errorf("%s: a loss is not told: %s", fixture, got)
		}
		laidOut(t, repo, map[string]string{"reports/q3.md": "q", "one/data/d.csv": "d"})
	}
	// The record lists what lies beside the trial for the checks. When the output folder holds the trial folder, no workspace has it.
	laidOut(t, repo, map[string]string{"up/t/trial.toml": "", "up/t/want.txt": "answer", "up/own.txt": "o", "up/runs/a-r1/state.json": "{}", "up/" + InputsFile: `{"recorded_at": "x", "ajx_files": [], "files": {"trial": {"want.txt": "x"}, "fixture": {"up/own.txt": "x"}}}`})
	if err := os.Mkdir(repo+"/up/plots", 0o755); err != nil {
		t.Fatal(err)
	}
	leaveOut := FixtureLeavesOut(M{"path": repo + "/up/t/trial.toml", "task": M{"fixture_dir": repo}, "trial": M{"output_dir": repo + "/up", "workspace_root": top + "/ws"}})
	if leaveOut(repo+"/up/own.txt") || leaveOut(repo+"/up/plots") || !leaveOut(repo+"/up/t/want.txt") {
		t.Error("the workspace gets an answer beside the trial, or not what the first attempt had")
	}
	sp := M{"path": repo + "/one/trial.toml", "task": M{"fixture_dir": repo}, "trial": M{"output_dir": repo + "/one/new", "workspace_root": top + "/ws"}}
	if files, _ := inputTree(sp, repo+"/two", func(string) bool { return false }); files["out/.gitignore"] != nil {
		t.Error("the first file of another trial is a starting file")
	}
}
