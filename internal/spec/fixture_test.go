package spec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixtureTrial is the layout `ajx init trials/x --fixture .` writes: a repo
// that holds the trial folder, with ajx's own folders inside the repo.
func fixtureTrial(t *testing.T) (repo string, sp M) {
	t.Helper()
	repo = Resolve(t.TempDir())
	trial := filepath.Join(repo, "trials", "x")
	for _, dir := range []string{"src/runs", "ajx-reports", "trials/x/ajx-reports/p/x/runs/r1/workspace",
		"trials/x/ajx-reports/p/old", "trials/x/.ajx-console", "work/abc", "tmp"} {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TMPDIR", filepath.Join(repo, "tmp"))
	return repo, M{"path": filepath.Join(trial, "trial.toml"), "task": M{"fixture_dir": repo},
		"trial": M{"output_dir": filepath.Join(trial, "ajx-reports", "p", "x"), "workspace_root": filepath.Join(repo, "work")}}
}

func TestFixtureFilterLeavesOutOnlyWhatAjxWrites(t *testing.T) {
	repo, sp := fixtureTrial(t)
	// A link in the fixture that leads to an earlier attempt is left out too.
	if err := os.Symlink("trials/x/ajx-reports/p/x/runs", filepath.Join(repo, "last-runs")); err != nil {
		t.Fatal(err)
	}
	leaveOut, err := FixtureFilter(sp, filepath.Join(repo, "work", "abc"))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"trials/x/ajx-reports": true, "trials/x/ajx-reports/p/old": true, "trials/x/.ajx-console": true,
		"work": true, "work/abc": true, "tmp": true, "last-runs": true,
		// The person's own folders with the same names stay.
		"ajx-reports": false, "src/runs": false, "src": false, "trials": false, "trials/x": false,
	} {
		if got := leaveOut(filepath.Join(repo, path)); got != want {
			t.Errorf("%s: left out %v, want %v", path, got, want)
		}
	}
}

func TestFixtureFilterKeepsSharedFoldersTheFixtureDoesNotHold(t *testing.T) {
	shared := Resolve(t.TempDir())
	repo, sp := fixtureTrial(t)
	if err := os.Mkdir(filepath.Join(shared, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", shared)
	sp["trial"].(M)["workspace_root"] = shared
	if err := os.Symlink(filepath.Join(shared, "data"), filepath.Join(repo, "data")); err != nil {
		t.Fatal(err)
	}
	leaveOut, err := FixtureFilter(sp, filepath.Join(shared, "abc"))
	if err != nil {
		t.Fatal(err)
	}
	if leaveOut(filepath.Join(repo, "data")) {
		t.Error("a link to the person's folder in the temp folder was left out")
	}
}

func TestFixtureInsideAnArchivedWorkspaceIsCopiedWhole(t *testing.T) {
	repo, sp := fixtureTrial(t)
	old := filepath.Join(repo, "trials", "x", "ajx-reports", "p", "x", "runs", "r1", "workspace")
	if err := os.MkdirAll(filepath.Join(old, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	sp["task"].(M)["fixture_dir"] = old
	leaveOut, err := FixtureFilter(sp, "")
	if err != nil {
		t.Fatal(err)
	}
	if leaveOut(filepath.Join(old, "src")) {
		t.Error("the fixture's own folder was left out")
	}
}

func TestFixtureFilterRefusesALinkThatLeadsBack(t *testing.T) {
	for name, link := range map[string][2]string{
		"packages/c/node_modules/a": {"../../a", "packages/a/node_modules/b/node_modules/c/node_modules/a"},
		"up":                        {"..", ""},
		"src/self":                  {".", "src/self"},
	} {
		t.Run(name, func(t *testing.T) {
			repo, sp := fixtureTrial(t)
			for _, l := range [][2]string{{"packages/a/node_modules/b", "../../b"}, {"packages/b/node_modules/c", "../../c"}, {name, link[0]}} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, l[0])), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(l[1], filepath.Join(repo, l[0])); err != nil {
					t.Fatal(err)
				}
			}
			_, err := FixtureFilter(sp, "")
			if !IsError(err) || !strings.HasPrefix(err.Error(), "task.fixture_dir has a link that leads back to a folder that holds it: "+link[1]) ||
				!strings.Contains(err.Error(), " in "+repo+". ") {
				t.Errorf("%s -> %s: %v", name, link[0], err)
			}
		})
	}
}

func TestFixtureProblemNamesTheSettingToChange(t *testing.T) {
	repo, sp := fixtureTrial(t)
	if got := FixtureProblem(sp); got != "" {
		t.Fatalf("a trial inside its fixture: %s", got)
	}
	for setting, want := range map[string]string{"output_dir": "set trial.output_dir to another folder",
		"workspace_root": "set trial.workspace_root to another folder"} {
		sp["task"].(M)["fixture_dir"] = sp["trial"].(M)[setting]
		if got := FixtureProblem(sp); !strings.HasSuffix(got, want) {
			t.Errorf("%s: %q", setting, got)
		}
		if _, err := FixtureFilter(sp, ""); !IsError(err) {
			t.Errorf("%s: the copy was not refused: %v", setting, err)
		}
	}
	sp["task"].(M)["fixture_dir"] = repo
	t.Setenv("TMPDIR", repo)
	if got := FixtureProblem(sp); !strings.Contains(got, "set TMPDIR to another folder") {
		t.Errorf("temp folder: %q", got)
	}
}
