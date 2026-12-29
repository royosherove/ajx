package spec

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// fixtureTrial is the layout `ajx init trials/x --fixture .` writes: a repo
// that holds the trial folder, with ajx's own folders inside the repo.
func fixtureTrial(t *testing.T) (repo string, sp M) {
	t.Helper()
	repo = Resolve(t.TempDir())
	trial := filepath.Join(repo, "trials", "x")
	for _, dir := range []string{"src/runs", "ajx-reports", "trials/x/ajx-reports/p/x/runs/r1/workspace",
		"trials/x/ajx-reports/p/old", "trials/x/.ajx-console", "trials/x/plugins/__pycache__", "work/abc", "tmp"} {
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
		"trials/x/plugins/__pycache__": true, "trials/x/plugins": false,
		"work": true, "work/abc": true, "tmp": true, "last-runs": true,
		// The person's own folders with the same names stay.
		"ajx-reports": false, "src/runs": false, "src": false, "trials": false, "trials/x": false,
	} {
		if got := leaveOut(filepath.Join(repo, path)); got != want {
			t.Errorf("%s: left out %v, want %v", path, got, want)
		}
	}
}

// Other trials of the same repo, and earlier `ajx ci --output` folders, write
// inside the fixture too. Their output is known by its plan file; a console's
// state folder by its name. An output folder kept as data is the person's when
// git tracks it, and nothing here is in git (whose_reports_test.go).
func TestFixtureFilterLeavesOutOtherTrialsOfTheSameRepo(t *testing.T) {
	repo, sp := fixtureTrial(t)
	plan := func(dir, trial string) {
		if err := os.MkdirAll(filepath.Join(repo, dir, "runs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, dir, "matrix-plan.json"), []byte(`{"trial_file": "`+trial+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan("trials/other/ajx-reports/p/other", filepath.Join(repo, "trials", "other", "trial.toml"))
	plan("ci-out/build-1", filepath.Join(repo, "trials", "x", "trial.toml"))
	plan("docs/example-report", "/somewhere/else/trial.toml")
	plan("docs/broken-report", "")
	for _, dir := range []string{"trials/other/.ajx-console", "docs/empty"} {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	plan("docs/relative-report", "trials/x/trial.toml") // ajx records the full path; this is not its plan
	// Links into the middle of ajx's folders, and one into the person's report folder.
	if err := os.WriteFile(filepath.Join(repo, "trials/other/.ajx-console/server.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"links/runs": "../trials/other/ajx-reports/p/other/runs",
		"links/key.json": "../trials/other/.ajx-console/server.json", "links/ci-runs": "../ci-out/build-1/runs",
		"links/example-runs": "../docs/example-report/runs"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
	// A pipe named like a plan file must not hold the check up.
	if err := os.Mkdir(filepath.Join(repo, "pipes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(repo, "pipes", "matrix-plan.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	leaveOut, err := FixtureFilter(sp, "")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"trials/other/ajx-reports/p/other": true, "ci-out/build-1": true, "trials/other/.ajx-console": true,
		"links/runs": true, "links/key.json": true, "links/ci-runs": true,
		"links/example-runs": true, "docs/example-report": true,
		"trials/other": false, "trials/other/ajx-reports": false, "ci-out": false, "links": false,
		"docs/broken-report": false, "docs/empty": false,
		"docs/relative-report": false, "pipes": false,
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
	// A link to the workspace root itself would bring in other attempts' workspaces.
	if err := os.Symlink(shared, filepath.Join(repo, "all-workspaces")); err != nil {
		t.Fatal(err)
	}
	if !leaveOut(filepath.Join(repo, "all-workspaces")) {
		t.Error("a link to the workspace root was followed")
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

// The folders above the fixture never decide what a link inside it means: a
// fixture under a folder named .ajx-console, or under its own output folder,
// keeps its links.
func TestLinksInsideAFixtureUnderAjxNamedFoldersAreKept(t *testing.T) {
	top := Resolve(t.TempDir())
	fixture := filepath.Join(top, ".ajx-console", "data")
	if err := os.MkdirAll(filepath.Join(fixture, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, "sub", "f.txt"), []byte("f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	trial := filepath.Join(fixture, "trial.toml")
	if err := os.WriteFile(filepath.Join(top, "matrix-plan.json"), []byte(`{"trial_file": "`+trial+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"link": "sub", "flink": "sub/f.txt"} {
		if err := os.Symlink(target, filepath.Join(fixture, name)); err != nil {
			t.Fatal(err)
		}
	}
	leaveOut, err := FixtureFilter(M{"path": trial, "task": M{"fixture_dir": fixture},
		"trial": M{"output_dir": top, "workspace_root": filepath.Join(Resolve(t.TempDir()), "ws")}}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link", "flink", "sub"} {
		if leaveOut(filepath.Join(fixture, name)) {
			t.Errorf("%s was left out", name)
		}
	}
}

func TestFixtureFilterRefusesALinkThatLeadsBack(t *testing.T) {
	for name, link := range map[string][2]string{
		"packages/c/node_modules/a": {"../../a", "packages/a/node_modules/b/node_modules/c/node_modules/a"},
		"up":                        {"..", "up/"},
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
	// The temp folder is this process's, not the trial's: only a command that copies refuses it.
	t.Setenv("TMPDIR", repo)
	if got := FixtureCopyProblem(sp); !strings.Contains(got, "set TMPDIR to another folder") {
		t.Errorf("temp folder: %q", got)
	}
	if got := FixtureProblem(sp); got != "" {
		t.Errorf("a command that copies nothing was refused: %q", got)
	}
}
