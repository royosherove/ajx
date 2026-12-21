package wizard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// real is the folder with its symlinks resolved (on macOS the temporary
// folder sits behind /var -> /private/var).
func real(t *testing.T, path string) string {
	t.Helper()
	out, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func fixtureLine(t *testing.T, trialFile string) string {
	t.Helper()
	text, err := os.ReadFile(trialFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(text), "\n") {
		if strings.HasPrefix(line, "fixture_dir = ") {
			return strings.TrimSpace(strings.SplitN(strings.TrimPrefix(line, "fixture_dir = "), " #", 2)[0])
		}
	}
	t.Fatalf("no fixture_dir line in %s", trialFile)
	return ""
}

// A relative --fixture is written relative to the trial folder, wherever it
// is, so the file holds no home path and loads from any current folder.
func TestRelativeFixtureStaysRelativeToTheTrialFolder(t *testing.T) {
	root := real(t, t.TempDir())
	for _, dir := range []string{"trial/inside", "trial/..data", "shared/orders", "elsewhere", "target"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The trial folder reached through a link, and a fixture that is a link.
	if err := os.Symlink(filepath.Join(root, "trial"), filepath.Join(root, "trial-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "target"), filepath.Join(root, "trial", "linked")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	cases := []struct{ name, dir, given, want, loads string }{
		{"inside", "trial", "trial/inside", `"inside"`, "trial/inside"},
		{"inside, trailing slash", "trial", "trial/inside/", `"inside"`, "trial/inside"},
		{"inside, with dots", "trial", "./trial/../trial/inside", `"inside"`, "trial/inside"},
		{"outside", "trial", "shared/orders", `"../shared/orders"`, "shared/orders"},
		{"outside, with dots", "trial", "trial/../shared/orders/", `"../shared/orders"`, "shared/orders"},
		{"trial folder behind a link", "trial-link", "trial-link/inside", `"inside"`, "trial/inside"},
		{"outside, trial folder behind a link", "trial-link", "shared/orders", `"../shared/orders"`, "shared/orders"},
		{"a fixture that is a link keeps its name", "trial", "trial/linked", `"linked"`, "target"},
		{"absolute stays absolute", "trial", filepath.Join(root, "shared", "orders"),
			tomlString(filepath.Join(root, "shared", "orders")), "shared/orders"},
		{"absolute inside, a name that starts with dots", "trial", filepath.Join(root, "trial", "..data"), `"..data"`, "trial/..data"},
		{"absolute inside is written relative, as before", "trial", filepath.Join(root, "trial", "inside"), `"inside"`, "trial/inside"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Write(Options{Dir: c.dir, Product: "demo", Fixture: c.given, Force: true})
			if err != nil || !r.Valid {
				t.Fatalf("%+v %v", r, err)
			}
			if got := fixtureLine(t, r.TrialFile); got != c.want {
				t.Fatalf("fixture_dir = %s, want %s", got, c.want)
			}
			if !strings.HasPrefix(c.want, `"/`) && strings.Contains(string(mustRead(t, r.TrialFile)), root) {
				t.Fatalf("a relative fixture put the folder %s into the file", root)
			}
			// It loads from another current folder, and names the same folder.
			t.Chdir(filepath.Join(root, "elsewhere"))
			defer t.Chdir(root)
			sp, err := spec.Load(r.TrialFile, spec.LoadOpts{SkipReadiness: true})
			if err != nil {
				t.Fatal(err)
			}
			if got := util.S(util.Get(sp, "task", "fixture_dir")); got != filepath.Join(root, c.loads) {
				t.Fatalf("loaded fixture %s, want %s", got, filepath.Join(root, c.loads))
			}
		})
	}
}

// init never writes a trial that `ajx run` refuses: a fixture that is the
// workspace root the file is written with, or the temp folder.
func TestFixtureThatRunWouldRefuseIsRefusedByInit(t *testing.T) {
	root := real(t, t.TempDir())
	if err := os.Mkdir(filepath.Join(root, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	for given, want := range map[string]string{"/tmp": "set trial.workspace_root to another folder",
		"repo": "set TMPDIR to another folder"} {
		t.Setenv("TMPDIR", filepath.Join(root, "repo"))
		_, err := Write(Options{Dir: "trial", Product: "demo", Fixture: given})
		if !spec.IsError(err) || !strings.HasPrefix(err.Error(), "--fixture: task.fixture_dir ") || !strings.Contains(err.Error(), want) {
			t.Errorf("--fixture %s: %v", given, err)
		}
		if _, err := os.Stat(filepath.Join(root, "trial")); err == nil {
			t.Errorf("--fixture %s: a trial folder was written", given)
		}
	}
	// The layouts init does write load: the repo that holds the trial, and the trial folder itself.
	t.Setenv("TMPDIR", root)
	for dir, given := range map[string]string{"repo/trials/x": "repo", "repo/t": "repo/t"} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		r, err := Write(Options{Dir: dir, Product: "demo", Fixture: given})
		if err != nil || !r.Valid {
			t.Fatalf("init %s --fixture %s: %+v %v", dir, given, r, err)
		}
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A relative fixture inside the trial folder moves with it.
func TestRelativeFixtureSurvivesMovingTheTrialFolder(t *testing.T) {
	root := real(t, t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, "trial", "fx"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	if r, err := Write(Options{Dir: "trial", Product: "demo", Fixture: "trial/fx"}); err != nil || !r.Valid {
		t.Fatalf("%+v %v", r, err)
	}
	if err := os.Rename(filepath.Join(root, "trial"), filepath.Join(root, "moved")); err != nil {
		t.Fatal(err)
	}
	sp, err := spec.Load(filepath.Join(root, "moved", "trial.toml"), spec.LoadOpts{SkipReadiness: true})
	if err != nil || util.S(util.Get(sp, "task", "fixture_dir")) != filepath.Join(root, "moved", "fx") {
		t.Fatalf("after the move: %v %v", util.Get(sp, "task", "fixture_dir"), err)
	}
}

func TestMissingFixtureIsRefusedAndNothingIsWritten(t *testing.T) {
	root := real(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(root, "a-file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	for _, given := range []string{"nope", "a-file", "../nope/", filepath.Join(root, "nope")} {
		_, err := Write(Options{Dir: "trial", Product: "demo", Fixture: given})
		if err == nil || !strings.Contains(err.Error(), "fixture directory not found") {
			t.Fatalf("%s: %v", given, err)
		}
		if _, err := os.Stat(filepath.Join(root, "trial")); !os.IsNotExist(err) {
			t.Fatalf("%s: the trial folder was made", given)
		}
	}
}
